package retention

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// skipDeletes makes the database pass over the deletion of a chat record without
// an error, until undo.
func skipDeletes(t *testing.T, db *gorm.DB, id string) (undo func()) {
	t.Helper()
	create := []string{"CREATE TRIGGER stays BEFORE DELETE ON llm_chat_records WHEN OLD.id = " + id + " BEGIN SELECT RAISE(IGNORE); END"}
	drop := "DROP TRIGGER stays"
	if isPostgres(db) {
		create = []string{
			"CREATE FUNCTION stays() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'",
			"CREATE TRIGGER stays BEFORE DELETE ON llm_chat_records FOR EACH ROW WHEN (OLD.id = " + id + ") EXECUTE FUNCTION stays()",
		}
		drop += " ON llm_chat_records"
	}
	for _, sql := range create {
		require.NoError(t, db.Exec(sql).Error)
	}
	return func() { require.NoError(t, db.Exec(drop).Error) }
}

// A run that leaves a chat record that had to go has failed. The other data sets
// go on, and the next pass tries again.
func TestPurge_RecordLeft_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(40))
		keep(db, compliance, ptr(40))
		event := func() {
			for _, dataset := range []models.RetentionDataset{logs, compliance} {
				storeEvent(t, db, dataset, ago(50), ago(50))
			}
		}
		event()
		old(t, db, ago(60), 3)
		old(t, db, ago(50), 3)
		undo := skipDeletes(t, db, "2")

		first := purge(t, s)
		assert.Equal(t, []result{
			{logs, models.RetentionBatch, 1, models.RetentionDone},
			{compliance, models.RetentionBatch, 1, models.RetentionDone},
			{chats, models.RetentionBatch, 5, models.RetentionFailed},
		}, results(first))
		require.Len(t, first, 3)
		assert.Equal(t, "1 expired chat records were not deleted", first[2].Error)
		assert.False(t, first[2].Repeated)

		// The row that says what was removed stays, and the repeats share one.
		failed := result{chats, models.RetentionBatch, 0, models.RetentionFailed}
		for range 3 {
			runs := purge(t, s)
			require.Equal(t, []result{failed}, results(runs))
			assert.True(t, runs[0].Repeated)
		}
		assert.Equal(t, append(results(first), failed), storedRuns(t, db))

		undo()
		assert.Equal(t, []result{{chats, models.RetentionBatch, 1, models.RetentionDone}}, results(purge(t, s)))
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
		assert.Empty(t, purge(t, s))
	})
}

// A record that arrives during the run in a day that is already summarised is
// late, and not left behind.
func TestPurge_LateDuringRun_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		arrived := false
		s, _ := purger(t, db, func() {
			if !arrived {
				arrived = true
				old(t, db, ago(50), 1)
			}
		})
		old(t, db, ago(50), 3)
		assert.Equal(t, []result{
			{chats, models.RetentionBatch, 3, models.RetentionDone},
			{chats, models.RetentionLate, 1, models.RetentionDone},
		}, results(purge(t, s)))
		assert.True(t, arrived)
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
	})
}

// A day that was sealed too recently for the search, but not any more for the
// check after it, is not left behind either. The next pass deletes it.
func TestPurge_SealedJustBefore_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		recent, before := ago(60), ago(50)
		sealedBack := func(d time.Duration) {
			require.NoError(t, db.Model(&models.UsageDailyState{}).Where("day = ?", recent).
				Update("sealed_at", time.Now().UTC().Add(-d)).Error)
		}
		var c *testClock
		passed := false
		s, c := purger(t, db, func() {
			if !passed {
				passed = true
				c.run(40 * time.Second)
				if isPostgres(db) { // it goes by its own clock
					sealedBack(70 * time.Second)
				}
			}
		})
		old(t, db, recent, 2)
		old(t, db, before, 3)
		seal(t, s, recent, before)
		sealedAgo(t, db, time.Hour)
		sealedBack(30 * time.Second)

		assert.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionDone}}, results(purge(t, s)))
		assert.True(t, passed)
		assert.EqualValues(t, 2, left(t, db, recent))
	})
}
