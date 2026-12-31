package models_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const admin = uint(99)

// watched is a kind of thing with versions, for what both kinds do alike. After
// prepare, version 2 is stored, waits for approval and has no alert, and the next
// sighting of it opens one.
type watched struct {
	kind    models.IntegrityKind
	prepare func(i integrity, now time.Time)
	see     func(i integrity, now time.Time, calls ...*models.LedgerCallRows) int64
	store   func(tx *gorm.DB, calls []*models.LedgerCallRows, now time.Time) (models.IntegrityOpened, error)
	call    func(session string, v byte, at time.Time, flags ...string) *models.LedgerCallRows
	table   string
	column  string
}

var watchedKinds = map[string]watched{
	"tool definition": {
		kind: models.IntegrityToolDefinition,
		prepare: func(i integrity, now time.Time) {
			i.see(now, toolCall("a", 1, now), toolCall("a", 2, now))
			i.approve(1, now)
		},
		see: integrity.see, store: models.StoreToolDefinitions, call: toolCall, table: "tool_definition_pins", column: "definition_hash",
	},
	"instruction file": {
		kind: models.IntegrityInstructionFile,
		prepare: func(i integrity, now time.Time) {
			i.files(now, fileCall("a", 1, now), fileCall("a", 2, now))
			require.NoError(i.t, i.db.Create(&models.LedgerSettings{ID: 1, RetentionDays: 7, RequireApprovedFiles: true}).Error)
		},
		see: integrity.files, store: models.StoreInstructionFiles, call: fileCall, table: "instruction_file_versions", column: "content_hash",
	},
}

func (w watched) version(i integrity, v byte) (id uint) {
	i.t.Helper()
	require.NoError(i.t, i.db.Table(w.table).Where(w.column+" = ?", hash(v)).Order("id").Limit(1).Pluck("id", &id).Error)
	require.NotZero(i.t, id)
	return id
}

func (w watched) status(i integrity, id uint) (v models.IntegrityVersion) {
	i.t.Helper()
	require.NoError(i.t, i.db.Table(w.table).Select("status", "approved_by", "approved_at").Where("id = ?", id).Take(&v).Error)
	return v
}

func eachWatched(t *testing.T, test func(t *testing.T, i integrity, w watched)) {
	for name, w := range watchedKinds {
		t.Run(name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				migrateFiles(t, db)
				test(t, integrity{t, db}, w)
			})
		})
	}
}

// An approval closes the alert of its version, stops further ones, and changes
// nothing about any other version, nor about the same one in another namespace.
func TestApproveIntegrityVersion_Postgres(t *testing.T) {
	eachWatched(t, func(t *testing.T, i integrity, w watched) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		w.prepare(i, now)
		edge := "edge"
		there := w.call("e", 2, now, contextledger.FlagTags)
		there.Call.EdgeNamespace = &edge
		assert.EqualValues(t, 3, w.see(i, now, w.call("b", 2, now), w.call("b", 3, now), there))

		id, at := w.version(i, 2), now.Add(time.Minute)
		approved, err := models.ApproveIntegrityVersion(i.db, w.kind, id, admin, at)
		require.NoError(t, err)
		assert.True(t, approved)
		v := w.status(i, id)
		assert.Equal(t, models.IntegrityApproved, v.Status)
		assert.Equal(t, admin, v.ApprovedBy)
		assert.True(t, v.ApprovedAt.Equal(at))

		later := now.Add(2 * time.Hour)
		again := w.call("d", 2, later, contextledger.FlagTags)
		again.Call.EdgeNamespace = &edge
		assert.Zero(t, w.see(i, later, w.call("c", 2, later), w.call("c", 3, later), again))
		open := map[uint]bool{}
		for _, a := range i.alerts() {
			if a.VersionID != id {
				open[a.VersionID] = a.Status == models.IntegrityAlertOpen
				assert.Len(t, i.sessions(a.ID), 2)
				continue
			}
			assert.Equal(t, models.IntegrityAlertApproved, a.Status)
			assert.Equal(t, admin, a.ClosedBy)
			assert.True(t, a.ClosedAt.Equal(at))
			assert.True(t, a.LastSeenAt.Equal(now), "a closed alert is not seen any more: %s", a.LastSeenAt)
			assert.Equal(t, []string{"b"}, i.sessions(a.ID), "nor gets sessions")
		}
		assert.Len(t, open, 2)
		assert.NotContains(t, open, false)

		// Once more: it says who approved it first.
		approved, err = models.ApproveIntegrityVersion(i.db, w.kind, id, admin+1, later)
		require.NoError(t, err)
		assert.False(t, approved)
		assert.Equal(t, admin, w.status(i, id).ApprovedBy)

		_, err = models.ApproveIntegrityVersion(i.db, w.kind, 12345, admin, later)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		_, err = models.ApproveIntegrityVersion(i.db, "other", id, admin, later)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

// A path that hides something opens the alert of an approved file again. Who
// approves that closes it, and stays apart from who approved the content.
func TestApproveIntegrityVersion_PathAgain(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	migrateFiles(t, db)
	i, w := integrity{t, db}, watchedKinds["instruction file"]
	now := time.Now().UTC()
	w.prepare(i, now)
	id := w.version(i, 2)
	_, err := models.ApproveIntegrityVersion(db, w.kind, id, admin, now)
	require.NoError(t, err)
	for n := range 2 {
		at := now.Add(time.Duration(n+1) * time.Minute)
		assert.EqualValues(t, 1, w.see(i, at, w.call(string(rune('p'+n)), 2, at, contextledger.FlagPath)))
		closed, err := models.ApproveIntegrityVersion(db, w.kind, id, admin+1, at)
		require.NoError(t, err)
		assert.True(t, closed)
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, models.IntegrityAlertApproved, alerts[0].Status)
		assert.Equal(t, admin+1, alerts[0].ClosedBy)
		assert.Equal(t, admin, w.status(i, id).ApprovedBy)
	}
}

// An approval and a sighting at the same moment leave no open alert, whichever
// of them is first. Neither sees what the other has not committed.
func TestApproveIntegrityVersion_Race_Postgres(t *testing.T) {
	for name, w := range watchedKinds {
		for _, sightingFirst := range []bool{true, false} {
			order := map[bool]string{true: "sighting first", false: "approval first"}[sightingFirst]
			t.Run(name+", "+order, func(t *testing.T) {
				db := pgtest.OpenPostgres(t, pgtest.MaxConns)
				migrateFiles(t, db)
				i := integrity{t, db}
				now := time.Now().UTC().Truncate(time.Microsecond)
				w.prepare(i, now)
				id := w.version(i, 2)
				sight := func(tx *gorm.DB) error {
					_, err := w.store(tx, []*models.LedgerCallRows{w.call("b", 2, now)}, now)
					return err
				}
				approve := func(tx *gorm.DB) error {
					_, err := models.ApproveIntegrityVersion(tx, w.kind, id, admin, now)
					return err
				}
				first, second := approve, sight
				if sightingFirst {
					first, second = sight, approve
				}
				tx := db.Begin()
				defer tx.Rollback()
				require.NoError(t, first(tx))
				done := make(chan error, 1)
				go func() { done <- db.Transaction(second) }()
				waitForLock(t, db, "integrity_alerts")
				require.NoError(t, tx.Commit().Error)
				require.NoError(t, <-done)

				assert.Equal(t, models.IntegrityApproved, w.status(i, id).Status)
				alerts := i.alerts()
				require.Len(t, alerts, 1)
				assert.Equal(t, map[bool]string{true: models.IntegrityAlertApproved, false: models.IntegrityAlertNever}[sightingFirst], alerts[0].Status)
				assert.Equal(t, admin, alerts[0].ClosedBy)
				if !sightingFirst {
					assert.Empty(t, i.sessions(alerts[0].ID), "no session for a closed alert")
				}
			})
		}
	}
}

// A version approved without ever having an alert is in no list of alerts. Once it
// has one, it is there as any other.
func TestApproveIntegrityVersion_NeverAlerted_Postgres(t *testing.T) {
	eachWatched(t, func(t *testing.T, i integrity, w watched) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		w.prepare(i, now)
		id := w.version(i, 2)
		_, err := models.ApproveIntegrityVersion(i.db, w.kind, id, admin, now)
		require.NoError(t, err)
		listed := func(status string) int64 {
			_, n, err := models.ListIntegrityAlerts(i.db, models.IntegrityAlertFilter{Status: status}, 0, 50)
			require.NoError(t, err)
			return n
		}
		for _, status := range []string{"", models.IntegrityAlertOpen, models.IntegrityAlertApproved, models.IntegrityAlertNever} {
			assert.Zero(t, listed(status), status)
		}
		require.Len(t, i.alerts(), 1)
		prune := func(at time.Time) int {
			_, err := models.PruneToolDefinitionPins(i.db, at)
			require.NoError(t, err)
			_, err = models.PruneInstructionFiles(i.db, at)
			require.NoError(t, err)
			return len(i.alerts())
		}
		assert.Equal(t, 1, prune(now.Add(59*time.Minute)), "a call that is being stored may need it")
		if w.kind == models.IntegrityInstructionFile {
			assert.EqualValues(t, 1, w.see(i, now, w.call("p", 2, now, contextledger.FlagPath)))
			assert.EqualValues(t, 1, listed(models.IntegrityAlertOpen))
			closed, err := models.ApproveIntegrityVersion(i.db, w.kind, id, admin, now)
			require.NoError(t, err)
			assert.True(t, closed)
			assert.EqualValues(t, 1, listed(models.IntegrityAlertApproved))
			require.NoError(t, i.db.Exec("DELETE FROM integrity_alert_sessions").Error)
		}
		assert.Zero(t, prune(now.Add(61*time.Minute)))
		again, err := models.ApproveIntegrityVersion(i.db, w.kind, id, admin+1, now)
		require.NoError(t, err)
		assert.False(t, again)
		assert.Empty(t, i.alerts())
		assert.Zero(t, w.see(i, now, w.call("z", 2, now)), "still approved")
	})
}

// The retention may run after an approval, while a call that read the version
// before it is still being stored. That call opens no alert for what is approved.
func TestApproveIntegrityVersion_RetentionWhileStored_Postgres(t *testing.T) {
	for name, w := range watchedKinds {
		t.Run(name, func(t *testing.T) {
			db := pgtest.OpenPostgres(t, pgtest.MaxConns)
			migrateFiles(t, db)
			i := integrity{t, db}
			now := time.Now().UTC().Truncate(time.Microsecond)
			w.prepare(i, now)
			// The call waits for its App's count, with the version read.
			require.NoError(t, db.Create(&models.IntegrityAlertLimit{Kind: w.kind, Namespace: models.DefaultNamespace, AppID: 1, Day: now.Truncate(24 * time.Hour), ActiveAt: now}).Error)
			hold := db.Begin()
			defer hold.Rollback()
			require.NoError(t, hold.Exec("SELECT 1 FROM integrity_alert_limits FOR UPDATE").Error)
			var opened models.IntegrityOpened
			done := make(chan error, 1)
			go func() {
				done <- db.Transaction(func(tx *gorm.DB) (err error) {
					opened, err = w.store(tx, []*models.LedgerCallRows{w.call("b", 2, now)}, now)
					return err
				})
			}()
			waitForLock(t, db, "integrity_alert_limits")
			_, err := models.ApproveIntegrityVersion(db, w.kind, w.version(i, 2), admin, now)
			require.NoError(t, err)
			_, err = models.PruneToolDefinitionPins(db, now)
			require.NoError(t, err)
			_, err = models.PruneInstructionFiles(db, now)
			require.NoError(t, err)
			require.NoError(t, hold.Commit().Error)
			require.NoError(t, <-done)
			assert.Empty(t, opened.Alerts)
			for _, a := range i.alerts() {
				assert.NotEqual(t, models.IntegrityAlertOpen, a.Status)
			}
		})
	}
}

// Closing the alert about too many changes says who and when, and changes no
// count. It stays closed for the day.
func TestCloseIntegrityAlertLimit_Postgres(t *testing.T) {
	eachFlood(t, func(t *testing.T, db *gorm.DB, f flood) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		f.see(t, db, now, f.call(1, 0, 1, now), f.call(2, 0, 1, now))
		require.NoError(t, db.Exec("UPDATE integrity_alert_limits SET opened = ?", alertsPerDay).Error)
		key := models.IntegrityLimitKey{Kind: f.kind, Namespace: models.DefaultNamespace, AppID: 1}
		closed, err := models.CloseIntegrityAlertLimit(db, key, admin, now)
		require.NoError(t, err)
		assert.False(t, closed, "there is no alert yet")

		f.see(t, db, now, f.call(1, 5, 7, now), f.call(2, 5, 7, now))
		before := f.limit(t, db, 1)
		require.Equal(t, models.IntegrityAlertOpen, before.Status)
		closed, err = models.CloseIntegrityAlertLimit(db, key, admin, now)
		require.NoError(t, err)
		assert.True(t, closed)
		after := f.limit(t, db, 1)
		assert.True(t, after.ClosedAt.Equal(now))
		before.Status, before.ClosedBy, before.ClosedAt = models.IntegrityAlertClosed, admin, after.ClosedAt
		assert.Equal(t, before, after)
		assert.Equal(t, models.IntegrityAlertOpen, f.limit(t, db, 2).Status, "the other App's")

		closed, err = models.CloseIntegrityAlertLimit(db, key, admin+1, now)
		require.NoError(t, err)
		assert.False(t, closed)
		assert.Equal(t, admin, f.limit(t, db, 1).ClosedBy)
	})
}
