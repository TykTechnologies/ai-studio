package retention

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// skipDeletes makes the database pass over the deletion of chat records without an
// error, until undo. which is a condition on OLD.
func skipDeletes(t *testing.T, db *gorm.DB, which string) (undo func()) {
	t.Helper()
	create := []string{"CREATE TRIGGER stays BEFORE DELETE ON llm_chat_records WHEN " + which + " BEGIN SELECT RAISE(IGNORE); END"}
	drop := "DROP TRIGGER stays"
	if isPostgres(db) {
		create = []string{
			"CREATE OR REPLACE FUNCTION stays() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'",
			"CREATE TRIGGER stays BEFORE DELETE ON llm_chat_records FOR EACH ROW WHEN (" + which + ") EXECUTE FUNCTION stays()",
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
		undo := skipDeletes(t, db, "OLD.id = 2")

		first := purge(t, s)
		assert.Equal(t, []result{
			{logs, models.RetentionBatch, 1, models.RetentionDone},
			{compliance, models.RetentionBatch, 1, models.RetentionDone},
			{chats, models.RetentionBatch, 5, models.RetentionFailed},
		}, results(first))
		require.Len(t, first, 3)
		assert.Equal(t, "expired chat records that were not deleted: 1", first[2].Error)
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
// late, and not left behind. The check reads that day, as another of its records is
// never deleted.
func TestPurge_LateDuringRun_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		arrived := false
		s, _ := purger(t, db, func() {
			if !arrived {
				arrived = true
				old(t, db, ago(50), 1)
			}
		})
		n := checks(t, db)
		old(t, db, ago(50), 3)
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = NULL WHERE id = 1").Error)
		assert.Equal(t, []result{
			{chats, models.RetentionBatch, 2, models.RetentionDone},
			{chats, models.RetentionLate, 1, models.RetentionDone},
		}, results(purge(t, s)))
		assert.True(t, arrived)
		assert.Equal(t, 1, *n)
		assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}))
	})
}

// sealedAMinuteAgo moves the seal of a day to where, by the clock of the deletion,
// its records can go from now on.
func sealedAMinuteAgo(t *testing.T, s *Service, day time.Time) {
	t.Helper()
	now, err := s.databaseTime(s.db)
	assert.NoError(t, err)
	assert.NoError(t, s.db.Model(&models.UsageDailyState{}).Where("day = ?", day).Update("sealed_at", now.UTC().Add(-reportTime)).Error)
}

// The records of a day that was sealed too recently for the last search stay for the
// next pass. The check doesn't count them, even if they could go by then.
func TestPurge_SealedJustBefore_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		recent, before := ago(60), ago(50)
		var s *Service
		var c *testClock
		passed := false
		s, c = purger(t, db, func() {
			if !passed {
				passed = true
				c.run(time.Second)
				sealedAMinuteAgo(t, s, recent)
				c.run(time.Second)
			}
		})
		old(t, db, recent, 2)
		old(t, db, before, 3)
		seal(t, s, recent, before)
		require.NoError(t, db.Model(&models.UsageDailyState{}).Where("day = ?", before).Update("sealed_at", time.Now().UTC().Add(-time.Hour)).Error)

		assert.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionDone}}, results(purge(t, s)))
		assert.True(t, passed)
		assert.EqualValues(t, 2, left(t, db, recent))

		// That day hasn't been checked yet.
		skipDeletes(t, db, "OLD.id > 0")
		sealedAgo(t, db, time.Hour)
		runs := purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
		assert.Equal(t, "expired chat records that were not deleted: 2", runs[0].Error)
	})
}

// Also when the check has to wait for a lock.
func TestPurge_CheckWaits_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	s, _ := purger(t, db, nil)
	old(t, db, ago(50), 2)
	seal(t, s, ago(50))
	unlocked := make(chan struct{})
	held := false
	require.NoError(t, db.Callback().Row().Before("*").Register("test:lock", func(tx *gorm.DB) {
		if held || !strings.HasPrefix(tx.Statement.SQL.String(), "SELECT COUNT(*) FROM (SELECT 1 FROM llm_chat_records") {
			return
		}
		held = true
		other := db.Session(&gorm.Session{NewDB: true}).Begin()
		assert.NoError(t, other.Exec("LOCK TABLE llm_chat_records IN ACCESS EXCLUSIVE MODE").Error)
		go func() {
			defer close(unlocked)
			defer other.Commit()
			assert.Eventually(t, func() bool {
				var waiting int64
				err := db.Raw("SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()").Scan(&waiting).Error
				return err == nil && waiting > 0
			}, 30*time.Second, 10*time.Millisecond)
			sealedAMinuteAgo(t, s, ago(50))
		}()
	}))
	for _, run := range purge(t, s) {
		assert.Equal(t, models.RetentionDone, run.Outcome, run.Error)
	}
	require.True(t, held)
	<-unlocked
	assert.EqualValues(t, 2, count(t, db, &models.LLMChatRecord{}))
}

// checks counts the searches of a check in the chat records.
func checks(t *testing.T, db *gorm.DB) *int {
	t.Helper()
	n := new(int)
	require.NoError(t, db.Callback().Row().Before("*").Register("test:checks", func(tx *gorm.DB) {
		if strings.HasPrefix(tx.Statement.SQL.String(), "SELECT COUNT(*) FROM (SELECT 1 FROM llm_chat_records") {
			*n++
		}
	}))
	return n
}

// The check reads chat records only of days that still have some: not after a
// healthy run, and once for each cutoff when some are never deleted.
func TestPurge_CheckReadsLittle_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		n := checks(t, db)
		old(t, db, ago(60), 3)
		old(t, db, ago(50), 3)
		require.NoError(t, db.Delete(&models.LLMChatRecord{}, 2).Error) // softly
		assert.Equal(t, []result{{chats, models.RetentionBatch, 6, models.RetentionDone}}, results(purge(t, s)))
		old(t, db, ago(50), 1) // late
		assert.Equal(t, []result{{chats, models.RetentionLate, 1, models.RetentionDone}}, results(purge(t, s)))
		assert.Empty(t, purge(t, s))
		assert.Zero(t, *n)

		s, _ = purger(t, db, nil)
		keep(db, chats, ptr(35))
		old(t, db, ago(37), 3)
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = NULL WHERE id = (SELECT MAX(id) FROM llm_chat_records)").Error)
		assert.Equal(t, []result{{chats, models.RetentionBatch, 2, models.RetentionDone}}, results(purge(t, s)))
		assert.Equal(t, 1, *n)
		assert.Empty(t, purge(t, s))
		assert.Equal(t, 1, *n)
	})
}

// It counts no further than it has to, with 1,000 and with 1,001 left in two days.
func TestPurge_ManyLeft_Postgres(t *testing.T) {
	for _, second := range []int{1, 2} {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			s, _ := purger(t, db, nil)
			n := checks(t, db)
			skipDeletes(t, db, "OLD.id > 0")
			for i, step := range []struct {
				records, searches int
				left              string
			}{
				{checkUpTo - 1, 1, "999"},
				{second, 2, "at least 1000"},
				{1, 2, "at least 1000"},
			} {
				*n = 0
				old(t, db, ago(60-i), step.records)
				runs := purge(t, s)
				require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
				assert.Equal(t, "expired chat records that were not deleted: "+step.left, runs[0].Error)
				assert.Equal(t, step.searches, *n)
			}
		})
	}
}

// A check that takes too long fails nothing, and is tried again only for another
// cutoff.
func TestPurge_CheckGivenUp_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		skipDeletes(t, db, "OLD.id = 2")
		old(t, db, ago(50), 3)
		s.checkFor = time.Nanosecond
		assert.Equal(t, []result{{chats, models.RetentionBatch, 2, models.RetentionDone}}, results(purge(t, s)))
		s.checkFor = checkTime
		old(t, db, ago(45), 3)
		assert.Equal(t, []result{{chats, models.RetentionBatch, 3, models.RetentionDone}}, results(purge(t, s)), "the same cutoff")
		failed := []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}
		old(t, db, ago(3), 1) // or the clock seems wrong at the start
		restarted, _ := purger(t, db, nil)
		assert.Equal(t, failed, results(purge(t, restarted)), "a restart")
		keep(db, chats, ptr(39))
		assert.Equal(t, failed, results(purge(t, s)), "another cutoff")
	})
}

// What it has found by then does count.
func TestPurge_CheckRunsOut_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		s.checkFor = 3 * time.Second
		n := checks(t, db)
		require.NoError(t, db.Callback().Row().After("test:checks").Before("gorm:row").Register("test:slow", func(tx *gorm.DB) {
			if *n == 2 {
				*n++
				<-tx.Statement.Context.Done()
			}
		}))
		skipDeletes(t, db, "OLD.id > 0")
		old(t, db, ago(60), 3)
		old(t, db, ago(50), 2)
		for _, left := range []string{"at least 3", "5"} { // the second time it isn't slow
			runs := purge(t, s)
			require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
			assert.Equal(t, "expired chat records that were not deleted: "+left, runs[0].Error)
		}
	})
}

// After a check that passed, a later run for the same cutoff is checked too, and so
// is the one after it when that run failed or was stopped.
func TestPurge_CheckedAgain_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		failed := []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}
		old(t, db, ago(60), 1)
		assert.Equal(t, []result{{chats, models.RetentionBatch, 1, models.RetentionDone}}, results(purge(t, s)))

		undo := skipDeletes(t, db, "OLD.id > 0")
		old(t, db, ago(50), 2)
		for range 3 {
			assert.Equal(t, failed, results(purge(t, s)))
		}
		undo()
		assert.Equal(t, []result{{chats, models.RetentionBatch, 2, models.RetentionDone}}, results(purge(t, s)))

		old(t, db, ago(45), 1)
		leads, wait := true, s.wait
		s.wait = func(ctx context.Context, d time.Duration) error {
			if d == reportTime+time.Second {
				leads = false // the day is sealed, and nothing deleted
			}
			return wait(ctx, d)
		}
		_, err := s.Purge(context.Background(), func() bool { return leads })
		require.NoError(t, err)
		require.False(t, leads)
		require.EqualValues(t, 1, left(t, db, ago(45)))
		skipDeletes(t, db, "OLD.id > 0")
		assert.Equal(t, failed, results(purge(t, s)))
	})
}

// Only the time limit gives a check up: not an error, nor Studio stopping. The next
// pass checks again.
func TestPurge_CheckInterrupted_Postgres(t *testing.T) {
	for _, stops := range []bool{false, true} {
		pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
			s, _ := purger(t, db, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := true
			require.NoError(t, db.Callback().Row().Before("*").Register("test:interrupt", func(tx *gorm.DB) {
				if !first || !strings.HasPrefix(tx.Statement.SQL.String(), "SELECT COUNT(*) FROM (SELECT 1 FROM llm_chat_records") {
					return
				}
				if first = false; stops {
					cancel()
				} else {
					_ = tx.AddError(errors.New("no answer"))
				}
			}))
			skipDeletes(t, db, "OLD.id = 2")
			old(t, db, ago(50), 3)
			outcome := models.RetentionFailed
			if stops {
				outcome = models.RetentionStopped
			}
			runs, err := s.Purge(ctx, always)
			require.NoError(t, err)
			require.Equal(t, []result{{chats, models.RetentionBatch, 2, outcome}}, results(runs))
			assert.Equal(t, !stops, strings.Contains(runs[0].Error, "no answer"))
			runs = purge(t, s)
			require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
			assert.Equal(t, "expired chat records that were not deleted: 1", runs[0].Error)
		})
	}
}

// A run that wasn't checked, as a day needed a repair, doesn't count as checked.
func TestPurge_CheckedAfterRepair_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		wrong, day := ago(60), ago(50)
		old(t, db, wrong, 1)
		old(t, db, day, 3)
		seal(t, s, wrong, day)
		sealedAgo(t, db, time.Hour)
		skipDeletes(t, db, "OLD.id = 3")
		wrongDay := db.Model(&models.UsageDailyState{}).Where("day = ?", wrong).Session(&gorm.Session{})
		require.NoError(t, wrongDay.Update("records", 2).Error)
		runs := purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionBatch, 2, models.RetentionFailed}}, results(runs))
		assert.Contains(t, runs[0].Error, "needs a repair")

		require.NoError(t, db.Exec("DELETE FROM llm_chat_records WHERE id = 1").Error)
		require.NoError(t, wrongDay.Update("records", 0).Error)
		runs = purge(t, s)
		require.Equal(t, []result{{chats, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
		assert.Equal(t, "expired chat records that were not deleted: 1", runs[0].Error)
	})
}
