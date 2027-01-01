package studio

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/services/retention"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func withoutLicense(t *testing.T) {
	prev := newLicensingService
	t.Cleanup(func() { newLicensingService = prev })
	newLicensingService = func(licensing.Config, *gorm.DB) licensing.Service { return anyLicense{} }
}

// storeAll stores a row of that time in each of the three tables.
func storeAll(t *testing.T, db *gorm.DB, at time.Time) {
	t.Helper()
	m := gorm.Model{CreatedAt: at}
	require.NoError(t, db.Create(&models.LLMChatRecord{Model: m, TimeStamp: at, AppID: 1, LLMID: 1, Name: "m", Vendor: "v", Currency: "USD", TotalTokens: 5, Cost: 7}).Error)
	require.NoError(t, db.Create(&models.ProxyLog{Model: m, TimeStamp: at, AppID: 1}).Error)
	require.NoError(t, db.Create(&models.ComplianceEvent{Model: m, TimeStamp: at, AppID: 1}).Error)
}

// purging says whether a goroutine is in the retention's loop. It looks for
// safe.Loop, as the goroutine around it can outlive Stop for a moment: it tells
// Stop that the loop has ended, and ends itself after that.
func purging() bool {
	stacks := make([]byte, 16<<20)
	for _, g := range strings.Split(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
		if strings.Contains(g, "pkg/safe.Loop(") && strings.Contains(g, "services/retention.(*Service).Start.") {
			return true
		}
	}
	return false
}

// before counts the rows of each table from before a time.
func before(t *testing.T, db *gorm.DB, at time.Time) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range []string{"llm_chat_records", "proxy_logs", "compliance_events"} {
		var n int64
		require.NoError(t, db.Table(table).Where("time_stamp < ?", at).Count(&n).Error)
		out[table] = n
	}
	return out
}

// An upgraded installation, where nobody has set a period: a pass runs in every
// edition, and everything is still there. The second start shows that a pass does
// delete, but only the data set that has a period.
func TestStudioKeepsEverythingByDefault_Postgres(t *testing.T) {
	withoutLicense(t)
	forEachStudioDatabase(t, func(t *testing.T, opts Options) {
		s, err := New(opts)
		require.NoError(t, err)
		stopStudio(t, s)
		db, now := opts.DB, time.Now().UTC()
		for _, days := range []int{3 * 365, 400, 100, 50} {
			storeAll(t, db, now.AddDate(0, 0, -days))
		}
		storeAll(t, db, now.Add(-time.Hour)) // in use: nothing is held because of the clock
		all := map[string]int64{"llm_chat_records": 4, "proxy_logs": 4, "compliance_events": 4}
		month := now.AddDate(0, 0, -30)

		// A pass closes the run that a crash left. then runs before Studio stops, which
		// would cut the pass off.
		passed := func(then func(s *Studio)) {
			t.Helper()
			left := models.RetentionRun{Dataset: models.RetentionProxyLogs, Method: models.RetentionBatch, Cutoff: now, StartedAt: now, Outcome: models.RetentionRunning}
			require.NoError(t, db.Create(&left).Error)
			s, err := New(opts)
			require.NoError(t, err)
			assert.Eventually(t, func() bool {
				var outcome string
				err := db.Model(&models.RetentionRun{}).Where("id = ?", left.ID).Pluck("outcome", &outcome).Error
				return err == nil && outcome == models.RetentionInterrupted
			}, 20*time.Second, 20*time.Millisecond, "no pass has run")
			then(s)
			require.True(t, purging(), "purging looks for the wrong function")
			stopStudio(t, s)
			assert.False(t, purging(), "Stop leaves the loop running")
		}
		count := func(model any) (n int64) {
			t.Helper()
			require.NoError(t, db.Model(model).Count(&n).Error)
			return n
		}

		passed(func(s *Studio) {
			// Whole, on what Studio has set up, however far its own pass has come.
			runs, err := s.retention.Purge(context.Background(), func() bool { return true })
			require.NoError(t, err)
			assert.Empty(t, runs)
		})
		assert.Equal(t, all, before(t, db, month))
		assert.Zero(t, count(&models.RetentionSetting{}))
		assert.Zero(t, count(&models.UsageDailyState{}), "a day was sealed")
		assert.Zero(t, count(&models.UsageDaily{}))
		assert.EqualValues(t, 1, count(&models.RetentionRun{}), "only the one of the crash")

		days := 60
		require.NoError(t, db.Create(&models.RetentionSetting{Dataset: models.RetentionProxyLogs, RetentionDays: &days}).Error)
		opts.Config.Performance.RetentionDays = 45
		admin := models.NewUser()
		admin.Email, admin.Name, admin.IsAdmin, admin.EmailVerified = "retention@example.com", "Retention", true, true
		require.NoError(t, admin.Create(db))
		passed(func(s *Studio) {
			assert.Eventually(t, func() bool {
				var n int64
				return db.Model(&models.ProxyLog{}).Where("time_stamp < ?", month).Count(&n).Error == nil && n == 1
			}, 20*time.Second, 20*time.Millisecond, "Studio's own pass deletes nothing")
			// The state is this replica's, or a former leader could overwrite the next
			// one's. The API reads the minimum by Studio's configuration.
			var status models.RetentionStatus
			require.NoError(t, db.First(&status).Error)
			assert.NotEmpty(t, status.Node)
			assert.Equal(t, s.nodeID, status.Node)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/retention-settings", nil)
			req.Header.Set("Authorization", "Bearer "+admin.APIKey)
			w := httptest.NewRecorder()
			s.HTTPHandler().ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"minimum_days":46`)
		})
		assert.Equal(t, map[string]int64{"llm_chat_records": 4, "proxy_logs": 1, "compliance_events": 4}, before(t, db, month))
		assert.Zero(t, count(&models.UsageDailyState{}), "a day was sealed")
	})
}

// Studio starts with a wrong clock. The records that this process stores have the
// time of that clock, so they say nothing, however early they come.
func TestStudioRetentionLooksBeforeItRecords_Postgres(t *testing.T) {
	withoutLicense(t)
	forEachStudioDatabase(t, func(t *testing.T, opts Options) {
		s, err := New(opts)
		require.NoError(t, err)
		stopStudio(t, s)
		db := opts.DB
		storeAll(t, db, time.Now().UTC().AddDate(0, 0, -100))
		days := 60
		require.NoError(t, db.Create(&models.RetentionSetting{Dataset: models.RetentionProxyLogs, RetentionDays: &days}).Error)

		started, recorded := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(recorded)
			for analytics.GetHandler() == nil {
				select {
				case <-started:
					if analytics.GetHandler() == nil { // New has failed
						return
					}
				case <-time.After(time.Millisecond):
				}
			}
			analytics.RecordProxyLog(context.Background(), &models.ProxyLog{TimeStamp: time.Now(), AppID: 2})
		}()
		s, err = New(opts)
		close(started)
		require.NoError(t, err)
		defer stopStudio(t, s)
		<-recorded
		require.Eventually(t, func() bool {
			var n int64
			return db.Model(&models.ProxyLog{}).Where("app_id = 2").Count(&n).Error == nil && n == 1
		}, 10*time.Second, 20*time.Millisecond)

		_, err = s.retention.Purge(context.Background(), func() bool { return true })
		require.ErrorIs(t, err, retention.ErrClock)
		assert.EqualValues(t, 1, before(t, db, time.Now().AddDate(0, 0, -30))["proxy_logs"])
	})
}
