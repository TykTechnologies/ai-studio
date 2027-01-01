package retention

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func always() bool { return true }

const (
	chats      = models.RetentionChatRecords
	logs       = models.RetentionProxyLogs
	compliance = models.RetentionComplianceEvents
)

// purger is a Service that doesn't wait: the seals are moved back instead. pause
// is called for each pause between batches.
func purger(t *testing.T, db *gorm.DB, pause func()) (*Service, *testClock) {
	t.Helper()
	notAtMidnight()
	s, c := startStudio(t, db, 0)
	s.lateAfter = New(db, performance(35)).lateAfter
	require.NoError(t, s.lookForNewest(context.Background()))
	between := 150 * time.Millisecond // enough for the writers that wait
	if isPostgres(db) {
		between = 20 * time.Millisecond
	}
	s.wait = func(_ context.Context, d time.Duration) error {
		switch d {
		case between:
			if pause != nil {
				pause()
			}
		case reportTime + time.Second:
			sealedAgo(t, db, 2*time.Minute)
		case settleTime, checkpointPoll:
		default:
			t.Errorf("a wait of %s", d)
		}
		return nil
	}
	return s, c
}

// purge is a pass that is expected to work.
func purge(t *testing.T, s *Service) []Run {
	t.Helper()
	runs, err := s.Purge(context.Background(), always)
	require.NoError(t, err)
	return runs
}

// result is what matters of a run.
type result struct {
	dataset models.RetentionDataset
	method  string
	rows    int64
	outcome string
}

func results(runs []Run) []result {
	var out []result
	for _, r := range runs {
		out = append(out, result{r.Dataset, r.Method, r.RowsRemoved, r.Outcome})
	}
	return out
}

// storedRuns are the rows of retention_runs.
func storedRuns(t *testing.T, db *gorm.DB) []result {
	t.Helper()
	var rows []models.RetentionRun
	require.NoError(t, db.Order("id").Find(&rows).Error)
	var out []result
	for _, r := range rows {
		out = append(out, result{r.Dataset, r.Method, r.RowsRemoved, r.Outcome})
	}
	return out
}

// left is how many chat records there are of a day.
func left(t *testing.T, db *gorm.DB, day time.Time) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Unscoped().Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", day, day.AddDate(0, 0, 1))).Count(&n).Error)
	return n
}

func TestPurge_Batches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		pauses := 0
		s, _ := purger(t, db, func() { pauses++ })
		for _, dataset := range []models.RetentionDataset{chats, logs, compliance} {
			keep(db, dataset, ptr(40))
		}
		old(t, db, ago(60), 5)
		old(t, db, ago(42), 2*deleteBatch+10)
		boundary := record(ago(40).Add(-time.Millisecond))
		boundary.CreatedAt = ago(40)
		store(t, db, boundary)
		old(t, db, ago(40), 3)
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			storeEvent(t, db, dataset, ago(40).Add(-time.Millisecond), ago(40).Add(-time.Millisecond))
			storeEvent(t, db, dataset, ago(40), ago(40))
		}
		before := report(t, db)

		runs := purge(t, s)
		want := []result{
			{logs, models.RetentionBatch, 1, models.RetentionDone},
			{compliance, models.RetentionBatch, 1, models.RetentionDone},
			{chats, models.RetentionBatch, 2*deleteBatch + 16, models.RetentionDone},
		}
		assert.Equal(t, want, results(runs))
		assert.Equal(t, want, storedRuns(t, db))
		for _, r := range runs {
			assert.True(t, r.Cutoff.Equal(ago(40)), "%s: %s", r.Dataset, r.Cutoff)
			assert.WithinDuration(t, time.Now(), r.StartedAt, time.Minute)
		}
		assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))
		assert.EqualValues(t, 3, left(t, db, ago(40)))
		assert.EqualValues(t, 1, count(t, db, &models.ProxyLog{}))
		assert.EqualValues(t, 1, count(t, db, &models.ComplianceEvent{}))
		assert.Equal(t, before, report(t, db))
		assert.Equal(t, 1+1+1+3+1, pauses, "one after each batch")

		assert.Empty(t, purge(t, s), "nothing is due")
		assert.Equal(t, want, storedRuns(t, db))
	})
}

// More days than are sealed at once.
func TestPurge_ManyDays(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	for i := range sealAtOnce + 3 {
		old(t, db, ago(50+i), 2)
	}
	assert.Equal(t, []result{{chats, models.RetentionBatch, 2 * (sealAtOnce + 3), models.RetentionDone}}, results(purge(t, s)))
	assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
}

// Without a period nothing happens at all: also no complaint about a database
// that the purge couldn't work with.
func TestPurge_KeepEverything_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 3)
	s, c := purger(t, db, nil)
	keep(db, chats, nil)
	old(t, db, ago(400), 3)
	require.NoError(t, db.Exec("ALTER SEQUENCE llm_chat_records_id_seq CACHE 50").Error)
	assert.Empty(t, purge(t, s))
	c.ahead = -time.Hour
	assert.Empty(t, purge(t, s), "nor about the clock")
	c.ahead = 0
	keep(db, logs, ptr(40))
	assert.Empty(t, purge(t, s), "another data set has one")
	assert.Empty(t, storedRuns(t, db))
	assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))

	keep(db, chats, ptr(40))
	runs := purge(t, s)
	require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
	assert.Contains(t, runs[0].Error, "CACHE 50")
}

func TestPurge_NeverUnsealed_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		old(t, db, ago(60), 2)
		purge(t, s)
		old(t, db, ago(50), 3)
		fail := "no room"
		require.NoError(t, db.Callback().Create().Before("*").Register("test:fail", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.([]models.UsageDaily); ok && fail != "" {
				_ = tx.AddError(errors.New(fail))
			}
		}))
		first := result{chats, models.RetentionBatch, 2, models.RetentionDone}
		failed := result{chats, models.RetentionBatch, 0, models.RetentionFailed}
		for i, c := range []struct {
			fail     string
			repeated bool
			stored   []result
		}{
			{"no room", false, []result{first, failed}},
			{"no room", true, []result{first, failed}},
			{"no power", false, []result{first, failed, failed}},
		} {
			fail = c.fail
			runs := purge(t, s)
			require.Equal(t, []result{failed}, results(runs), "pass %d", i)
			assert.Contains(t, runs[0].Error, c.fail)
			assert.Equal(t, c.repeated, runs[0].Repeated, "pass %d", i)
			assert.Equal(t, c.stored, storedRuns(t, db), "pass %d", i)
			assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))
		}
		fail = ""
		assert.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionDone}}, results(purge(t, s)))
	})
}

// While a transaction that writes chat records is open, none are sealed or
// deleted.
func TestPurge_OpenTransaction_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 5)
	s, _ := purger(t, db, nil)
	old(t, db, ago(60), 2)
	seal(t, s, ago(60))
	sealedAgo(t, db, time.Hour)
	old(t, db, ago(50), 2)
	tx := db.Begin()
	t.Cleanup(func() { tx.Rollback() })
	r := record(time.Now())
	require.NoError(t, tx.Create(&r).Error)
	runs := purge(t, s)
	require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
	assert.Contains(t, runs[0].Error, ErrWriting.Error())
	assert.EqualValues(t, 4, count(t, db, &models.LLMChatRecord{}))
	require.NoError(t, tx.Rollback().Error)
	assert.Equal(t, []result{{chats, models.RetentionBatch, 4, models.RetentionDone}}, results(purge(t, s)))
}

func TestPurge_GuardRaisedLater_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		s.conf = performance(60)
		for _, dataset := range []models.RetentionDataset{chats, logs} {
			keep(db, dataset, ptr(40))
			for _, day := range []int{50, 70} {
				if dataset == logs {
					storeEvent(t, db, dataset, ago(day), ago(day))
				} else {
					old(t, db, ago(day), 1)
				}
			}
		}
		assert.Equal(t, []result{{logs, models.RetentionBatch, 1, models.RetentionDone}, {chats, models.RetentionBatch, 1, models.RetentionDone}}, results(purge(t, s)))
		assert.EqualValues(t, 1, left(t, db, ago(50)))
		assert.EqualValues(t, 1, count(t, db, &models.ProxyLog{}))
		assert.Equal(t, map[models.RetentionDataset]int{chats: 61, logs: 61}, s.watch.raised)

		// A day that was sealed when the period was shorter isn't touched, nor
		// is its count looked at.
		s.conf = performance(0)
		old(t, db, ago(50), 1)
		seal(t, s, ago(50))
		sealedAgo(t, db, time.Hour)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 1).Error)
		keep(db, chats, ptr(90))
		keep(db, logs, ptr(90))
		old(t, db, ago(30), 1)
		assert.Empty(t, purge(t, s))
	})
}

// A period that is raised, or taken away, stops the deletion before the next
// batch.
func TestPurge_RetentionRaisedMidRun_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		var pause func()
		s, _ := purger(t, db, func() { pause() })
		for _, dataset := range []models.RetentionDataset{chats, logs} {
			for _, days := range []*int{ptr(90), nil} {
				require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
				require.NoError(t, db.Exec("DELETE FROM usage_daily_state").Error)
				require.NoError(t, db.Exec("DELETE FROM usage_daily").Error)
				pause = func() { keep(db, dataset, days) }
				keep(db, chats, nil)
				keep(db, logs, nil)
				keep(db, dataset, ptr(40))
				if dataset == chats {
					old(t, db, ago(50), 2*deleteBatch)
				} else {
					require.NoError(t, db.Exec("DELETE FROM proxy_logs").Error)
					rows := make([]models.ProxyLog, 2*deleteBatch)
					for i := range rows {
						rows[i] = models.ProxyLog{Model: gorm.Model{CreatedAt: ago(50)}, TimeStamp: ago(50)}
					}
					require.NoError(t, db.CreateInBatches(&rows, 200).Error)
				}
				assert.Equal(t, []result{{dataset, models.RetentionBatch, deleteBatch, models.RetentionDone}}, results(purge(t, s)))
				var n int64
				require.NoError(t, db.Table(string(dataset)).Count(&n).Error)
				assert.EqualValues(t, deleteBatch, n)
			}
		}

		// Before the first day is sealed. That isn't a failure.
		require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
		require.NoError(t, db.Exec("DELETE FROM usage_daily_state").Error)
		require.NoError(t, db.Exec("DELETE FROM usage_daily").Error)
		keep(db, chats, ptr(40))
		old(t, db, ago(50), 2)
		wait := s.wait
		s.wait = func(ctx context.Context, d time.Duration) error {
			if d == settleTime {
				keep(db, chats, ptr(90))
			}
			return wait(ctx, d)
		}
		assert.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionDone}}, results(purge(t, s)))
		assert.EqualValues(t, 2, left(t, db, ago(50)))
		assert.Zero(t, count(t, db, &models.UsageDailyState{}))
	})
}

func TestPurge_LosesLeaseMidRun_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		leading := true
		s, _ := purger(t, db, func() { leading = false })
		leads := func() bool { return leading }
		pass := func() []result {
			t.Helper()
			runs, err := s.Purge(context.Background(), leads)
			require.NoError(t, err)
			return results(runs)
		}
		old(t, db, ago(50), 2*deleteBatch)
		require.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, pass())
		assert.EqualValues(t, deleteBatch, left(t, db, ago(50)))
		assert.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, storedRuns(t, db))
		assert.Empty(t, pass(), "not the leader")
		other := models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, Outcome: models.RetentionRunning}
		require.NoError(t, db.Create(&other).Error)
		assert.Empty(t, pass())
		require.NoError(t, db.First(&other).Error)
		assert.Equal(t, models.RetentionRunning, other.Outcome, "the run of the leader")
		require.NoError(t, db.Delete(&other).Error)
		leading = true
		require.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, pass())
		assert.Zero(t, left(t, db, ago(50)))

		// During the waits: before anything is sealed, and before the first batch.
		old(t, db, ago(45), 2)
		wait := s.wait
		for _, during := range []time.Duration{settleTime, reportTime + time.Second} {
			leading = true
			s.wait = func(ctx context.Context, d time.Duration) error {
				leading = leading && d != during
				return wait(ctx, d)
			}
			require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionStopped}}, pass(), during)
			assert.EqualValues(t, 2, left(t, db, ago(45)))
			var sealed int64
			require.NoError(t, db.Model(&models.UsageDailyState{}).Where("day = ?", ago(45)).Count(&sealed).Error)
			assert.Equal(t, during != settleTime, sealed == 1)
		}

		// When the time is up, the next pass goes on.
		leading = true
		require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
		require.NoError(t, db.Exec("DELETE FROM usage_daily_state").Error)
		require.NoError(t, db.Exec("DELETE FROM usage_daily").Error)
		s.wait = wait
		s2, c2 := purger(t, db, nil)
		wait2 := s2.wait
		s2.wait = func(ctx context.Context, d time.Duration) error { c2.uptime += workTime; return wait2(ctx, d) }
		old(t, db, ago(50), 2*deleteBatch)
		require.NoError(t, db.Callback().Update().After("*").Register("test:slow", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "purged") {
				c2.uptime += workTime
			}
		}))
		runs, err := s2.Purge(context.Background(), always)
		require.NoError(t, err)
		require.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, results(runs))
		assert.GreaterOrEqual(t, runs[0].DurationMS, workTime.Milliseconds())
		require.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, results(purge(t, s2)))
		assert.Empty(t, purge(t, s2))
	})
}

func TestPurge_ComplianceOnlyWhenSet_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(40))
		storeEvent(t, db, compliance, ago(400), ago(400))
		assert.Empty(t, purge(t, s))
		keep(db, compliance, ptr(40))
		require.NoError(t, db.Exec("UPDATE retention_settings SET confirmed_at = NULL").Error)
		assert.Empty(t, purge(t, s), "not confirmed")
		assert.NotContains(t, s.watch.raised, compliance, "it isn't even looked at")
		assert.EqualValues(t, 1, count(t, db, &models.ComplianceEvent{}))
		keep(db, compliance, ptr(40))
		// Tool rules look for a user's recent events by created_at.
		storeEvent(t, db, compliance, ago(60), time.Now())
		assert.Equal(t, []result{{compliance, models.RetentionBatch, 1, models.RetentionDone}}, results(purge(t, s)))
		assert.EqualValues(t, 1, count(t, db, &models.ComplianceEvent{}))
	})
}

// A day with a wrong count keeps all of its records, and the others go.
func TestPurge_MismatchedDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		wrong, next := ago(60), ago(55)
		old(t, db, wrong, 4)
		old(t, db, next, 3)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
		seal(t, s, wrong)
		sealedAgo(t, db, time.Hour)
		oldWithID(t, db, wrong, 2, wrong)

		runs := purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionFailed}}, results(runs))
		assert.Contains(t, runs[0].Error, wrong.Format(time.DateOnly)+" needs a repair")
		assert.NotContains(t, runs[0].Error, next.Format(time.DateOnly))
		assert.NotContains(t, runs[0].Error, "not deleted", "a day that needs a repair isn't also left behind")
		assert.EqualValues(t, 4, left(t, db, wrong))
		assert.Zero(t, left(t, db, next))

		// The row that says what was removed stays as it is; the repeats share one.
		for range 2 {
			runs = purge(t, s)
			require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
			assert.True(t, runs[0].Repeated)
			assert.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionFailed}, {chats, models.RetentionBatch, 0, models.RetentionFailed}}, storedRuns(t, db))
		}
	})
}

// A day that is sealed short by this pass is found before its records go.
func TestPurge_SealedShort_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		day := ago(50)
		old(t, db, day, 4)
		old(t, db, ago(49), 1)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
		slipped := false
		require.NoError(t, db.Callback().Update().After("*").Register("test:slip", func(tx *gorm.DB) {
			if !slipped && strings.Contains(tx.Statement.SQL.String(), "sealed_at") {
				slipped = true
				r := record(day.Add(time.Hour))
				r.ID, r.CreatedAt = 2, day
				assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Create(&r).Error)
			}
		}))
		runs := purge(t, s)
		require.True(t, slipped)
		require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
		assert.Equal(t, 1, strings.Count(runs[0].Error, "needs a repair"), "said once")
		assert.EqualValues(t, 4, left(t, db, day))
		assert.EqualValues(t, 1, count(t, db, &models.UsageDailyState{}), "no other day is sealed after it")
	})
}

// Late records are added whatever the setting, and whatever the clock says.
func TestPurge_LateRecords_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, c := purger(t, db, nil)
		day, expired := ago(60), ago(50)
		old(t, db, day, 2)
		purge(t, s)
		added := result{chats, models.RetentionLate, 1, models.RetentionDone}
		requests := func() (n int64) {
			for _, row := range summaries(t, db) {
				n += row.Requests
			}
			return n
		}
		keep(db, chats, nil)
		old(t, db, day, 1)
		assert.Equal(t, []result{added}, results(purge(t, s)), "keep everything")
		assert.EqualValues(t, 3, requests())
		assert.Empty(t, purge(t, s), "none")

		keep(db, chats, ptr(40))
		keep(db, logs, ptr(40))
		storeEvent(t, db, logs, expired, expired)
		doubtful := func(what string) {
			t.Helper()
			before := requests()
			old(t, db, day, 1)
			runs, err := s.Purge(ctx, always)
			require.ErrorIs(t, err, ErrClock, what)
			assert.Equal(t, []result{added}, results(runs), what)
			assert.Equal(t, before+1, requests(), what)
			assert.EqualValues(t, 1, left(t, db, expired), what)
			assert.EqualValues(t, 1, count(t, db, &models.UsageDailyState{}), what)
			assert.EqualValues(t, 1, count(t, db, &models.ProxyLog{}), what)
		}
		old(t, db, expired, 1)
		if isPostgres(db) {
			c.ahead = -time.Hour
			doubtful("the clocks differ")
		}
		c.ahead = 40 * day24
		doubtful("a jump")
		c.ahead = 0
		doubtful("the hold after it")
	})
}

// AddLate stops when the counter of ids is set back while it runs.
func TestPurge_LateCounterSetBack_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, func() { setLastID(t, db, 1) })
		day := ago(60)
		old(t, db, day, 2)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		deleteSealed(t, db)
		keep(db, chats, nil)
		old(t, db, day, lateBatch+5)
		runs := purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionLate, lateBatch, models.RetentionFailed}}, results(runs))
		assert.Contains(t, runs[0].Error, ErrIDs.Error())
		assert.EqualValues(t, 5, left(t, db, day))
	})
}

// The statements of a pass don't wait for a database that fails over.
func TestPurge_StatementsAreNotHeld_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		sqlDB, err := db.DB()
		require.NoError(t, err)
		held := dbhold.New(sqlDB, time.Minute, nil, 0)
		dialector := gorm.Dialector(sqlite.Dialector{Conn: held})
		if isPostgres(db) {
			dialector = postgres.New(postgres.Config{Conn: held})
		}
		through, err := gorm.Open(dialector, &gorm.Config{})
		require.NoError(t, err)
		s, _ := purger(t, db, nil)
		s.db = through
		statements := 0
		check := func(tx *gorm.DB) {
			statements++
			assert.NotSame(t, held, tx.Statement.ConnPool, tx.Statement.SQL.String())
		}
		on := through.Callback()
		require.NoError(t, errors.Join(
			on.Query().After("*").Register("test:pool", check), on.Row().After("*").Register("test:pool", check),
			on.Raw().After("*").Register("test:pool", check), on.Create().After("*").Register("test:pool", check),
			on.Update().After("*").Register("test:pool", check), on.Delete().After("*").Register("test:pool", check)))
		s.watch.looked = false // the pass looks for the newest record
		require.Empty(t, purge(t, s))
		old(t, db, ago(60), 2)
		require.Len(t, purge(t, s), 1)
		old(t, db, ago(60), 1) // late
		require.Len(t, purge(t, s), 1)
		assert.Greater(t, statements, 20)
	})
}

// The number of rows removed is right wherever a pass is cut off, and the next
// one marks the run.
func TestPurge_Interrupted_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		cut := true
		s, _ := purger(t, db, func() {
			if cut {
				panic(errCrash)
			}
		})
		old(t, db, ago(50), deleteBatch+7)
		assert.PanicsWithError(t, errCrash.Error(), func() { _, _ = s.Purge(context.Background(), always) })
		assert.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionRunning}}, storedRuns(t, db))
		cut = false
		purge(t, s)
		assert.Equal(t, []result{
			{chats, models.RetentionBatch, deleteBatch, models.RetentionInterrupted},
			{chats, models.RetentionBatch, 7, models.RetentionDone},
		}, storedRuns(t, db))
	})
}

// Studio stops: the run says so, and isn't a failure.
func TestPurge_Cancelled_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx, cancel := context.WithCancel(context.Background())
		s, _ := purger(t, db, cancel)
		old(t, db, ago(50), deleteBatch+7)
		runs, err := s.Purge(ctx, always)
		require.NoError(t, err)
		want := []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}
		assert.Equal(t, want, results(runs))
		assert.Equal(t, want, storedRuns(t, db))
	})
}

// A row without a time is never deleted, and stays in reports of all time.
func TestPurge_RowsWithoutTime_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		day := ago(50)
		old(t, db, day, 6)
		old(t, db, ago(1), 1)
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			keep(db, dataset, ptr(40))
			for range 6 {
				storeEvent(t, db, dataset, day, day)
			}
		}
		for _, table := range []string{"llm_chat_records", "proxy_logs", "compliance_events"} {
			require.NoError(t, db.Exec("UPDATE "+table+" SET time_stamp = NULL WHERE id = 1").Error)
			require.NoError(t, db.Exec("UPDATE "+table+" SET created_at = NULL WHERE id = 2").Error)
		}
		// Stored by a clock that was ahead.
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = ? WHERE id = 3", time.Now().Add(time.Hour)).Error)
		kept := map[models.RetentionDataset]int64{chats: 3, logs: 2, compliance: 2}
		if !isPostgres(db) {
			for _, table := range []string{"llm_chat_records", "proxy_logs", "compliance_events"} {
				require.NoError(t, db.Exec("UPDATE "+table+" SET time_stamp = 'unknown' WHERE id = 4").Error)
				require.NoError(t, db.Exec("UPDATE "+table+" SET time_stamp = '2020-13-45 00:00:00' WHERE id = 6").Error)
			}
			kept = map[models.RetentionDataset]int64{chats: 5, logs: 4, compliance: 4}
		}
		total := func() (n int64) {
			src, err := models.ReadUsage(db, time.Time{}, time.Time{})
			require.NoError(t, err)
			require.NoError(t, src.Query.Select(src.Requests()).Scan(&n).Error)
			return n
		}
		require.EqualValues(t, 7, total())
		for i := range 2 {
			for _, r := range purge(t, s) {
				require.Zero(t, i, "a second run: %+v", r)
				assert.Equal(t, models.RetentionDone, r.Outcome)
			}
			assert.Equal(t, kept, s.watch.kept)
			assert.EqualValues(t, 7, total())
		}
		assert.Equal(t, kept[chats]+1, count(t, db, &models.LLMChatRecord{}))
		assert.Equal(t, kept[logs], count(t, db, &models.ProxyLog{}))
		assert.Equal(t, kept[compliance], count(t, db, &models.ComplianceEvent{}))
	})
}

// In every pause, another connection to SQLite can write at once.
func TestPurge_WritersGoOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "studio.db")
	open := func(timeout string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout="+timeout+"&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { sqlDB.Close() })
		return db
	}
	db := open("10000")
	require.NoError(t, models.InitModels(db))
	hurried := open("1")
	require.NoError(t, hurried.Exec("SELECT 1").Error)
	writes := 0
	s, _ := purger(t, db, func() {
		writes++
		r := record(time.Now())
		assert.NoError(t, hurried.Create(&r).Error)
	})
	day := ago(60)
	old(t, db, day, 1)
	purge(t, s)
	old(t, db, ago(50), 3*deleteBatch)
	old(t, db, day, 3*lateBatch) // late
	writes = 0
	assert.Equal(t, []result{
		{chats, models.RetentionBatch, 3 * deleteBatch, models.RetentionDone},
		{chats, models.RetentionLate, 3 * lateBatch, models.RetentionDone},
	}, results(purge(t, s)))
	assert.Equal(t, 3+2, writes)

	// With the real pauses, a writer that waits as long as Studio does.
	old(t, db, ago(45), 20*deleteBatch)
	real := s.wait
	s.wait = func(ctx context.Context, d time.Duration) error {
		if d == sqlitePause {
			return sleep(ctx, d)
		}
		return real(ctx, d)
	}
	stop, slowest := make(chan struct{}), make(chan time.Duration)
	go func() {
		var most time.Duration
		for {
			select {
			case <-stop:
				slowest <- most
				return
			case <-time.After(5 * time.Millisecond):
			}
			r := record(time.Now())
			began := time.Now()
			assert.NoError(t, db.Create(&r).Error)
			most = max(most, time.Since(began))
		}
	}()
	purge(t, s)
	close(stop)
	assert.Less(t, <-slowest, 5*time.Second)
	assert.Zero(t, left(t, db, ago(45)))
}

// logged returns what is logged until the test ends. Not for a parallel test.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var to bytes.Buffer
	before := logger.Log.Logger()
	logger.Use(zerolog.New(&to))
	t.Cleanup(func() { logger.Use(before) })
	return &to
}

// walPages returns how many pages SQLite's write-ahead log has, and how many of them
// are in the database file, from the log's index: asking SQLite writes them back.
func walPages(t *testing.T, path string) (pages, done uint32) {
	t.Helper()
	index, err := os.ReadFile(path + "-shm")
	require.NoError(t, err)
	return binary.NativeEndian.Uint32(index[16:]), binary.NativeEndian.Uint32(index[96:])
}

// What a batch has changed is in the database file before the next one, or the
// commit of another writer would do that, and wait for the disk.
func TestPurge_WritesBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "studio.db")
	db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { pool.Close() })
	require.NoError(t, models.InitModels(db))
	pauses, polls := 0, 0
	behind := func() uint32 {
		pages, done := walPages(t, path)
		return pages - done
	}
	held := false
	s, c := purger(t, db, func() {
		pauses++
		assert.Equal(t, held, behind() > 0)
	})
	day := ago(60)
	old(t, db, day, 1)
	purge(t, s)

	// Nothing else writes back: not the commits of the purge itself either.
	pool.SetMaxOpenConns(1)
	require.NoError(t, db.Exec("PRAGMA wal_autocheckpoint = 0").Error)
	old(t, db, ago(50), 3*deleteBatch)
	old(t, db, day, 3*lateBatch)
	require.NotZero(t, behind())
	pauses = 0
	purge(t, s)
	assert.Equal(t, 3+2, pauses)

	// A reader holds it up until it ends, or until the time of the pass is up.
	reader, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer reader.Close()
	read := func() *sql.Tx {
		tx, err := reader.Begin()
		require.NoError(t, err)
		var n int
		require.NoError(t, tx.QueryRow("SELECT COUNT(*) FROM apps").Scan(&n))
		return tx
	}
	wait := s.wait
	var tx *sql.Tx
	atPoll := func() {}
	s.wait = func(ctx context.Context, d time.Duration) error {
		if d == checkpointPoll {
			assert.NotZero(t, behind())
			polls++
			c.uptime += d
			atPoll()
		}
		return wait(ctx, d)
	}
	old(t, db, ago(48), 2*deleteBatch)
	tx = read()
	atPoll = func() {
		if polls == 3 {
			require.NoError(t, tx.Rollback())
		}
	}
	purge(t, s)
	assert.Equal(t, 3, polls)
	assert.Zero(t, left(t, db, ago(48)))

	old(t, db, ago(46), 3*deleteBatch)
	tx, held, atPoll = read(), true, func() {}
	polls = 0
	log := logged(t)
	assert.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, results(purge(t, s)))
	assert.Equal(t, int(workTime/checkpointPoll), polls)
	assert.Equal(t, 1, strings.Count(log.String(), "the purge of llm_chat_records waits: a transaction that reads is still open"))

	// It doesn't wait on when the lease is lost or Studio stops.
	polls = 0
	_, err = s.Purge(context.Background(), func() bool { return polls < 2 })
	require.NoError(t, err)
	assert.Equal(t, 2, polls)
	ctx, stop := context.WithCancel(context.Background())
	polls, atPoll = 0, func() {
		if polls == 2 {
			stop()
		}
	}
	_, err = s.Purge(ctx, always)
	assert.True(t, err == nil || errors.Is(err, context.Canceled), "%v", err)
	assert.Equal(t, 2, polls)
	require.NoError(t, tx.Rollback())
	held, atPoll = false, func() {}
	purge(t, s)
	assert.Zero(t, left(t, db, ago(46)))
}

// Without a write-ahead log there is nothing to write back, and a checkpoint that
// fails is logged once and holds nothing up.
func TestPurge_NoWriteAheadLog(t *testing.T) {
	for name, dsn := range map[string]string{
		"rollback journal": filepath.Join(t.TempDir(), "studio.db") + "?_journal_mode=DELETE&_txlock=immediate",
		"memory":           ":memory:",
		"failing":          ":memory:",
	} {
		t.Run(name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			t.Cleanup(func() { pool.Close() })
			require.NoError(t, models.InitModels(db))
			s, _ := purger(t, db, nil)
			wait := s.wait
			s.wait = func(ctx context.Context, d time.Duration) error {
				assert.NotEqual(t, checkpointPoll, d)
				return wait(ctx, d)
			}
			failed := 0
			log := logged(t)
			if name == "failing" {
				require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:fail", func(tx *gorm.DB) {
					if strings.Contains(tx.Statement.SQL.String(), "wal_checkpoint") {
						failed++
						tx.AddError(errors.New("disk I/O error"))
					}
				}))
			}
			old(t, db, ago(50), 2*deleteBatch)
			assert.Equal(t, []result{{chats, models.RetentionBatch, 2 * deleteBatch, models.RetentionDone}}, results(purge(t, s)))
			if name == "failing" {
				assert.Equal(t, 2, failed)
				assert.Equal(t, 1, strings.Count(log.String(), "writing back the changes to llm_chat_records: disk I/O error"))
			}
		})
	}
}

// A slow disk makes the batches smaller, deletions and late records alike, and a
// fast one full again.
func TestPurge_SlowDisk(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")+"?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { pool.Close() })
	require.NoError(t, models.InitModels(db))

	var sizes []int64
	before := int64(0)
	s, c := purger(t, db, func() {
		var now int64
		require.NoError(t, db.Raw("SELECT COUNT(*) FROM llm_chat_records").Scan(&now).Error)
		sizes = append(sizes, before-now)
		before = now
	})
	took := time.Duration(0)
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:slow", func(tx *gorm.DB) {
		// Half of it in the batch, whose commit may write back too.
		if sql := tx.Statement.SQL.String(); strings.Contains(sql, "wal_checkpoint") || strings.HasPrefix(sql, "DELETE FROM llm_chat_records") {
			c.uptime += took / 2
		}
	}))
	delete := func(n int) []int64 {
		old(t, db, ago(50), n)
		before, sizes = int64(n), nil
		purge(t, s)
		assert.Zero(t, left(t, db, ago(50)))
		return sizes
	}
	took = slowBatch + 2*time.Millisecond
	assert.Equal(t, []int64{1000, 500, 250, 125, 125}, delete(2000))
	took = slowBatch
	assert.Equal(t, []int64{125}, delete(250)) // late ones have no pause at the end
	took = 0
	assert.Equal(t, []int64{125, 250, 500, 1000, 1000}, delete(3000))
}

// SQLite keeps the zone a time was written in, and the text of such a time can be
// of another day than its UTC day.
func TestPurge_SQLiteZones(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	cutoff := ago(40)
	keep(db, chats, ptr(40))
	keep(db, logs, ptr(40))
	for _, hours := range []int{13, -10} {
		zone := time.FixedZone("", hours*3600)
		for _, at := range []time.Time{cutoff.Add(-time.Minute), cutoff.Add(time.Minute)} {
			r := record(at.In(zone))
			r.CreatedAt = at.In(zone)
			store(t, db, r)
			storeEvent(t, db, logs, at.In(zone), at.In(zone))
		}
	}
	assert.Equal(t, []result{{logs, models.RetentionBatch, 2, models.RetentionDone}, {chats, models.RetentionBatch, 2, models.RetentionDone}}, results(purge(t, s)))
	assert.EqualValues(t, 2, left(t, db, cutoff))
	assert.EqualValues(t, 2, count(t, db, &models.ProxyLog{}))
	assert.Empty(t, purge(t, s))
}

// A pass whose time is up when it has just sealed a day, and one of a new leader
// right after a seal, leave late records alone. A seal with a time from a clock
// that was far ahead doesn't.
func TestPurge_LateWaitsAfterSeal_Postgres(t *testing.T) {
	assert.Equal(t, reportTime, New(nil, performance(0)).lateAfter, "tests of other things turn it off")
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, c := purger(t, db, nil)
		day := ago(60)
		old(t, db, day, 2)
		old(t, db, ago(50), 2)
		old(t, db, ago(1), 1)
		// It comes while the first day is being sealed, which takes too long.
		late := false
		require.NoError(t, db.Callback().Create().After("*").Register("test:late", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*models.UsageDailyState); ok && !late {
				late = true
				c.uptime += workTime
				r := record(day.Add(time.Hour))
				assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Create(&r).Error)
			}
		}))
		stopped := []result{{chats, models.RetentionBatch, 0, models.RetentionStopped}, {chats, models.RetentionLate, 0, models.RetentionStopped}}
		runs := purge(t, s)
		require.True(t, late)
		assert.Equal(t, stopped, results(runs))
		assert.EqualValues(t, 3, left(t, db, day))

		other, _ := purger(t, db, nil)
		keep(db, chats, nil)
		sealedAgo(t, db, time.Second)
		waits := []result{{chats, models.RetentionLate, 0, models.RetentionStopped}}
		assert.Equal(t, waits, results(purge(t, other)), "another leader")
		sealedAgo(t, db, 50*time.Second)
		assert.Equal(t, waits, results(purge(t, other)))
		assert.EqualValues(t, 3, left(t, db, day))
		sealedAgo(t, db, -48*time.Hour)
		assert.Equal(t, []result{{chats, models.RetentionLate, 1, models.RetentionDone}}, results(purge(t, other)))
	})
}

// A run that was cut off is closed also when nothing is to be deleted any more.
func TestPurge_InterruptedThenOff(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	keep(db, chats, nil)
	require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: 5, Outcome: models.RetentionRunning}).Error)
	closed := []result{{logs, models.RetentionBatch, 5, models.RetentionInterrupted}}
	assert.Equal(t, closed, results(purge(t, s)))
	assert.Equal(t, closed, storedRuns(t, db))
	assert.Empty(t, purge(t, s))
}

// The same problem with other numbers stays one row, with the latest of them.
func TestPurge_SameProblem_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		failed := []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}
		var first, row models.RetentionRun
		check := func(repeated bool, text string) {
			t.Helper()
			runs := purge(t, s)
			require.Equal(t, failed, results(runs))
			assert.Equal(t, repeated, runs[0].Repeated)
			assert.Contains(t, runs[0].Error, text)
			row = models.RetentionRun{}
			require.NoError(t, db.Last(&row).Error)
			assert.Equal(t, row.ID, runs[0].ID)
			assert.Equal(t, row.Error, runs[0].Error)
			assert.WithinDuration(t, runs[0].StartedAt, row.StartedAt, time.Millisecond)
			if !repeated {
				first = row
			}
			assert.Equal(t, first.ID, row.ID)
			assert.Equal(t, repeated, row.StartedAt.After(first.StartedAt))
		}
		old(t, db, ago(50), 9)
		for i, last := range []uint{2, 3, 4} {
			setLastID(t, db, last)
			check(i > 0, fmt.Sprintf("the last id given out is %d,", last))
			assert.Len(t, storedRuns(t, db), 1)
		}
		setLastID(t, db, 9)

		// A sealed day that is one record short, and later fifty.
		seal(t, s, ago(50))
		sealedAgo(t, db, 2*time.Minute)
		for i, short := range []int{1, 50} {
			require.NoError(t, db.Exec("UPDATE usage_daily_state SET records = ?", 9+short).Error)
			check(i > 0, fmt.Sprintf("%d", 9+short))
			assert.Len(t, storedRuns(t, db), 2)
			assert.EqualValues(t, 9, left(t, db, ago(50)))
		}

		// A row that says what was removed is not overwritten.
		require.NoError(t, db.Model(&row).Update("rows_removed", 4).Error)
		runs := purge(t, s)
		assert.True(t, runs[0].Repeated)
		assert.Equal(t, []result{failed[0], {chats, models.RetentionBatch, 4, models.RetentionFailed}, failed[0]}, storedRuns(t, db))
		purge(t, s)
		assert.Len(t, storedRuns(t, db), 3)
	})
}

// A run that removed something has its own row, also when it fails like the one
// before it, which removed nothing.
func TestPurge_SameProblemAfterRemoving_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		wrong := ago(60)
		old(t, db, wrong, 4)
		seal(t, s, wrong)
		sealedAgo(t, db, time.Hour)
		require.NoError(t, db.Exec("UPDATE usage_daily_state SET records = 5").Error)
		nothing := result{chats, models.RetentionBatch, 0, models.RetentionFailed}
		first := purge(t, s)
		require.Equal(t, []result{nothing}, results(first))

		old(t, db, ago(55), 3)
		second := purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionFailed}}, results(second))
		assert.Equal(t, first[0].Error, second[0].Error)
		assert.NotEqual(t, first[0].ID, second[0].ID)
		assert.Equal(t, []result{nothing, results(second)[0]}, storedRuns(t, db))
	})
}

func TestProblem(t *testing.T) {
	assert.Equal(t, problem("2026-01-02 needs a repair: 5 were summed"), problem("2026-01-02 needs a repair: 17 were summed"))
	assert.NotEqual(t, problem("2026-01-02 needs a repair"), problem("2026-01-03 needs a repair"))
	assert.NotEqual(t, problem("no room"), problem("no power"))
}

// Events too: the lease and the time are looked at before each batch.
func TestPurge_EventsStopBetweenBatches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		leading := true
		var pause func()
		s, c := purger(t, db, func() { pause() })
		keep(db, chats, nil)
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			keep(db, logs, nil)
			keep(db, compliance, nil)
			keep(db, dataset, ptr(40))
			at := ago(50)
			var rows any = ptr(slices.Repeat([]models.ProxyLog{{Model: gorm.Model{CreatedAt: at}, TimeStamp: at}}, 3*deleteBatch))
			if dataset == compliance {
				rows = ptr(slices.Repeat([]models.ComplianceEvent{{Model: gorm.Model{CreatedAt: at}, TimeStamp: at}}, 3*deleteBatch))
			}
			require.NoError(t, db.CreateInBatches(rows, 200).Error)
			for i, stop := range []func(){
				func() { leading = false },
				func() { c.uptime += workTime },
			} {
				leading = true
				pause = stop
				if i == 1 { // a pause isn't work, so it has to pass in the batch
					pause = func() {}
					require.NoError(t, db.Callback().Create().After("*").Register("test:slow", func(tx *gorm.DB) {
						if _, ok := tx.Statement.Dest.(*models.RetentionRun); ok {
							stop()
						}
					}))
				}
				runs, err := s.Purge(context.Background(), func() bool { return leading })
				require.NoError(t, err)
				assert.Equal(t, []result{{dataset, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, results(runs), "%d", i)
				var n int64
				require.NoError(t, db.Table(string(dataset)).Count(&n).Error)
				assert.EqualValues(t, (2-i)*deleteBatch, n)
			}
			require.NoError(t, db.Callback().Create().Remove("test:slow"))
		}
	})
}

// Late records that another replica has just added are no failure.
func TestPurge_LateMovedByAnother_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 5)
	s, _ := purger(t, db, nil)
	day := ago(50)
	old(t, db, day, 1)
	purge(t, s)
	old(t, db, day, 3)
	pool, err := db.DB()
	require.NoError(t, err)
	moved := false
	require.NoError(t, db.Callback().Query().After("*").Register("test:moved", func(tx *gorm.DB) {
		// The search in the batch's transaction has found them.
		if sql := tx.Statement.SQL.String(); !moved && strings.Contains(sql, "NOT EXISTS") && strings.Contains(sql, "id IN") {
			moved = true
			_, err := pool.Exec("DELETE FROM llm_chat_records WHERE id = (SELECT MAX(id) FROM llm_chat_records)")
			assert.NoError(t, err)
		}
	}))
	runs := purge(t, s)
	require.True(t, moved)
	assert.Equal(t, []result{{chats, models.RetentionLate, 0, models.RetentionStopped}}, results(runs))
	assert.Empty(t, runs[0].Error)
	assert.Equal(t, []result{{chats, models.RetentionLate, 2, models.RetentionDone}}, results(purge(t, s)))
}

// When a day can't be sealed, the ones that this pass sealed before it still go.
func TestPurge_SealedBeforeFailure(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	old(t, db, ago(60), 2)
	old(t, db, ago(50), 3)
	require.NoError(t, db.Callback().Create().Before("*").Register("test:fail", func(tx *gorm.DB) {
		if rows, ok := tx.Statement.Dest.([]models.UsageDaily); ok && models.UTCDay(rows[0].Day).Equal(ago(50)) {
			_ = tx.AddError(errors.New("no room"))
		}
	}))
	assert.Equal(t, []result{{chats, models.RetentionBatch, 2, models.RetentionFailed}}, results(purge(t, s)))
	assert.Zero(t, left(t, db, ago(60)))
	assert.EqualValues(t, 3, left(t, db, ago(50)))
}
