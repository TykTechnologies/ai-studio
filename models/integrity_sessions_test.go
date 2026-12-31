package models_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The ids of what a batch opened are those of new alerts and of ones that are
// open again, not of those that were open.
func TestIntegrityOpened_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC()
		store := func(calls ...*models.LedgerCallRows) (ids []uint) {
			opened, err := models.StoreInstructionFiles(db, calls, now)
			require.NoError(t, err)
			return opened.Alerts
		}
		of := func(versions ...byte) (ids []uint) {
			for _, v := range versions {
				var id uint
				require.NoError(t, db.Model(&models.IntegrityAlert{}).Where("version_id = ?", watchedKinds["instruction file"].version(i, v)).Pluck("id", &id).Error)
				require.NotZero(t, id)
				ids = append(ids, id)
			}
			return ids
		}
		flag := contextledger.FlagTags
		// Rows of other alerts are there first, so that ids and positions differ.
		assert.ElementsMatch(t, store(fileCall("a", 5, now, flag), fileCall("a", 6, now, flag)), of(5, 6))
		assert.ElementsMatch(t, store(fileCall("b", 5, now, flag), fileCall("b", 1, now, flag), fileCall("b", 6, now, flag), fileCall("b", 9, now, flag)), of(1, 9))
		_, err := models.ApproveIntegrityVersion(db, models.IntegrityInstructionFile, watchedKinds["instruction file"].version(i, 5), []string{flag}, admin, now)
		require.NoError(t, err)
		assert.ElementsMatch(t, store(fileCall("c", 5, now, contextledger.FlagPath), fileCall("c", 6, now, flag), fileCall("c", 7, now, flag)), of(5, 7))
	})
}

// An alert has every session up to the limit, and one more to say that there
// were more. Sessions with a path that hides something have their own room, and
// one that is there is updated also when the alert is full.
func TestIntegrityAlertSessions_Limit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC()
		const limit = models.IntegrityAlertSessions
		see := func(prefix string, from, to int, flags ...string) {
			var calls []*models.LedgerCallRows
			for n := from; n < to; n++ {
				calls = append(calls, fileCall(fmt.Sprint(prefix, n), 1, now, flags...))
			}
			i.files(now, calls...)
		}
		has := func(all, hiding int64) {
			t.Helper()
			assert.Equal(t, all, count(t, db, "integrity_alert_sessions"))
			assert.Equal(t, hiding, count(t, db.Where("hiding_path = ?", true), "integrity_alert_sessions"))
		}
		see("s", 0, 1, contextledger.FlagTags)
		see("s", 0, limit-1)
		has(limit-1, 0)
		see("s", limit-5, limit)
		has(limit, 0)
		see("s", limit-5, limit+50)
		has(limit+1, 0)
		see("s", limit+50, limit+60)
		has(limit+1, 0)
		// Full for the others, not for these. The path of a session that is there is news.
		see("p", 0, 3, contextledger.FlagPath)
		see("s", 7, 8, contextledger.FlagPath)
		has(limit+4, 4)
		see("p", 0, limit+20, contextledger.FlagPath)
		see("s", limit+50, limit+60)
		has(2*limit+2, limit+1)

		// Another alert has its own.
		require.EqualValues(t, 1, i.files(now, fileCall("s1", 2, now, contextledger.FlagTags)))
		has(2*limit+3, limit+1)
	})
}

// Several calls of one session use up the room of one.
func TestIntegrityAlertSessions_Repeated_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC()
		const limit, added = models.IntegrityAlertSessions, 5
		var first, again []*models.LedgerCallRows
		for n := range limit - added {
			first = append(first, fileCall(fmt.Sprint("s", n), 1, now, contextledger.FlagTags))
		}
		for n := range 50 * added {
			again = append(again, fileCall(fmt.Sprint("new", n%added), 1, now, contextledger.FlagTags))
		}
		i.files(now, first...)
		require.EqualValues(t, limit-added, count(t, db, "integrity_alert_sessions"))
		i.files(now, again...)
		assert.EqualValues(t, limit, count(t, db, "integrity_alert_sessions"))
	})
}

// Full alerts are asked for the sessions of the batch that each one gets, and for
// no other of theirs.
func TestIntegrityAlertSessions_FullAlerts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Second)
		const versions = 20
		var first, again []*models.LedgerCallRows
		for v := range byte(versions) {
			first = append(first, fileCall("s0", v+1, now, contextledger.FlagTags))
			again = append(again, fileCall(fmt.Sprint("s", v), v+1, now.Add(time.Hour), contextledger.FlagTags), fileCall(fmt.Sprint("new", v), v+1, now, contextledger.FlagTags))
		}
		require.EqualValues(t, versions, i.files(now, first...))
		var one models.IntegrityAlertSession
		require.NoError(t, db.Take(&one).Error)
		var rows []models.IntegrityAlertSession
		for _, a := range i.alerts() {
			for n := 1; n <= models.IntegrityAlertSessions; n++ {
				s := one
				s.AlertID, s.SessionID = a.ID, fmt.Sprint("s", n)
				rows = append(rows, s)
			}
		}
		require.NoError(t, db.CreateInBatches(rows, 500).Error)

		var most int64
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("most", func(tx *gorm.DB) {
			if tx.Statement.Table == "integrity_alert_sessions" {
				most = max(most, tx.RowsAffected)
			}
		}))
		i.files(now.Add(time.Hour), again...)
		assert.EqualValues(t, versions, most, "one row of each alert")
		assert.EqualValues(t, versions*(models.IntegrityAlertSessions+1), count(t, db, "integrity_alert_sessions"))
	})
}
