package services

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fullablePostgresDB is an edge database on Postgres that can be made to
// refuse new analytics, budget usage and budget spend rows with disk_full, the
// error of a full volume. Rows that exist can still be updated.
func fullablePostgresDB(t *testing.T) (db *gorm.DB, limit func(on bool)) {
	t.Helper()
	db = openPostgresSchema(t)
	require.NoError(t, db.Exec(`CREATE FUNCTION refuse_row() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$`).Error)
	return db, func(on bool) {
		t.Helper()
		for _, table := range []string{"analytics_events", "budget_usage", "budget_spends"} {
			require.NoError(t, db.Exec("DROP TRIGGER IF EXISTS refuse_row ON "+table).Error)
			if on {
				// AFTER: an insert that finds its row stored already adds none.
				require.NoError(t, db.Exec("CREATE TRIGGER refuse_row AFTER INSERT ON "+table+" FOR EACH ROW EXECUTE FUNCTION refuse_row()").Error)
			}
		}
	}
}

// While the database is full the condition is reported as one, whatever the
// flushes between hold: budget usage alone, which only updates rows in
// place, still succeeds and used to end it, and the next analytics events
// began it again.
func TestDatabaseFull_BudgetUsageAloneDoesNotEndTheCondition(t *testing.T) {
	for name, open := range map[string]func(*testing.T) (*gorm.DB, func(bool)){"sqlite": sizeLimitedEdgeDB, "postgres": fullablePostgresDB} {
		t.Run(name, func(t *testing.T) {
			db, limit := open(t)
			_ = database.NoteWrite(database.WriteAnalytics, nil)
			t.Cleanup(func() { _ = database.NoteWrite(database.WriteAnalytics, nil) })
			const apps = 300 // more new budget_usage rows than the pages it has hold
			for i := 1; i <= 2*apps; i++ {
				require.NoError(t, db.Create(&database.App{Name: fmt.Sprintf("app-%d", i), IsActive: true}).Error)
			}
			logs := &lockedBuffer{}
			prev := log.Logger
			log.Logger = zerolog.New(logs).Level(zerolog.InfoLevel)
			t.Cleanup(func() { log.Logger = prev })

			start, end := ledgerPeriod()
			ledger := NewBudgetLedger(db)
			w := NewAnalyticsWriter(db, 10, 50, time.Hour) // not started: the test flushes
			w.SetLedger(ledger)
			seq := 0
			flush := func(events, usageOf int) {
				var batch []*database.AnalyticsEvent
				for range events {
					seq++
					batch = append(batch, &database.AnalyticsEvent{RequestID: fmt.Sprintf("r-%d", seq), AppID: 1, TimeStamp: time.Now(), RequestBody: strings.Repeat("b", 5000)})
				}
				for app := 1; app <= usageOf; app++ {
					ledger.Add(uint(app), start, end, 10, 1, 5, 5)
				}
				w.flush(batch)
			}
			check := func(full bool, began, ended int, step string) {
				t.Helper()
				_, _, failing := database.StorageStatus()
				if full {
					assert.Contains(t, failing, database.WriteAnalytics, step)
				} else {
					assert.NotContains(t, failing, database.WriteAnalytics, step)
				}
				assert.Equal(t, began, logs.count("The gateway's database has no room left"), "logged as begun: %s", step)
				assert.Equal(t, ended, logs.count("The gateway's database has room again"), "logged as ended: %s", step)
			}

			flush(1, 1)
			check(false, 0, 0, "there is room")

			limit(true)
			flush(20, 1)
			check(true, 1, 0, "events are refused")
			for range 3 {
				flush(0, 1)
				check(true, 1, 0, "usage alone is stored in place")
				flush(20, 1)
				check(true, 1, 0, "events are refused again")
			}
			usage := storedUsage(t, db, 1).TotalCost
			assert.Equal(t, 8.0, usage, "usage is stored meanwhile")

			limit(false)
			flush(0, 1)
			check(true, 1, 0, "usage alone does not show that there is room")
			flush(1, 0)
			check(false, 1, 1, "events are stored again")

			// Usage that needs new rows is refused as well. Storing it later
			// does not end the condition either: the events may still not fit.
			limit(true)
			flush(20, 0)
			check(true, 2, 1, "events are refused")
			flush(0, apps)
			check(true, 2, 1, "usage is refused too")
			limit(false)
			flush(0, 0)
			check(true, 2, 1, "the refused usage is stored")
			flush(1, 0)
			check(false, 2, 2, "events are stored again")

			// Without refused events the usage itself tells.
			limit(true)
			flush(0, 2*apps)
			check(true, 3, 2, "usage alone is refused")
			limit(false)
			flush(0, 0)
			check(false, 3, 3, "the refused usage is stored")
		})
	}
}
