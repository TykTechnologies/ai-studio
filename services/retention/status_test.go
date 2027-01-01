package retention

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func status(t *testing.T, s *Service) Status {
	t.Helper()
	out, err := s.Status(context.Background())
	require.NoError(t, err)
	return out
}

// off stores no period for any data set.
func off(db *gorm.DB) {
	for _, dataset := range models.RetentionDatasets {
		keep(db, dataset, nil)
	}
}

// Any replica can say what the purge does, although only the leader knows.
func TestStatus_FromAnotherReplica_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		leader, c := purger(t, db, nil)
		leader.SetNode("leader")
		page := New(db, performance(35)) // of a replica that doesn't purge
		page.SetNode("page")
		off(db)
		purge(t, leader)
		assert.Equal(t, Status{State: StatusOff}, status(t, page))
		assert.Zero(t, count(t, db, &models.RetentionStatus{}), "nothing is written while everything is kept")

		keep(db, logs, ptr(40))
		assert.Equal(t, Status{State: StatusPending}, status(t, page))
		require.NoError(t, db.Exec("UPDATE retention_settings SET updated_at = ?", time.Now().UTC().Add(-overdueAfter-time.Minute)).Error)
		assert.Equal(t, Status{State: StatusOverdue}, status(t, page))
		_, err := page.Purge(ctx, never)
		require.NoError(t, err)
		assert.Equal(t, StatusOverdue, status(t, page).State, "a replica that doesn't lead reports nothing")

		purge(t, leader)
		got := status(t, page)
		assert.Equal(t, models.RetentionIdle, got.State)
		assert.Equal(t, "leader", got.Node)
		assert.WithinDuration(t, time.Now(), got.CheckedAt, time.Minute)

		c.ahead += time.Hour // the clock jumps
		_, err = leader.Purge(ctx, always)
		require.ErrorIs(t, err, ErrClock)
		got = status(t, page)
		assert.Equal(t, models.RetentionWaiting, got.State)
		assert.Contains(t, got.Reason, "it jumped ahead")
		require.NotNil(t, got.WaitingUntil)
		assert.WithinDuration(t, time.Now().Add(time.Hour+clockHold), *got.WaitingUntil, time.Minute)

		// After the hold, only the difference to the database's clock is left.
		c.uptime += clockHold + time.Minute
		c.ahead += clockHold + time.Minute
		if isPostgres(db) {
			_, err = leader.Purge(ctx, always)
			require.ErrorIs(t, err, ErrClock)
			got = status(t, page)
			assert.Equal(t, models.RetentionWaiting, got.State)
			assert.Contains(t, got.Reason, "differ")
			assert.Nil(t, got.WaitingUntil, "it doesn't end by itself")
		}
		c.ahead = 0
		purge(t, leader)
		assert.Equal(t, models.RetentionIdle, status(t, page).State)

		require.NoError(t, db.Exec("UPDATE retention_status SET checked_at = ?", time.Now().UTC().Add(-overdueAfter-time.Minute)).Error)
		got = status(t, page)
		assert.Equal(t, StatusOverdue, got.State)
		assert.Equal(t, "leader", got.Node, "who reported last")
		keep(db, logs, ptr(41))
		assert.Equal(t, StatusPending, status(t, page).State, "just changed")

		broken := errors.New("no answer")
		require.NoError(t, db.Callback().Query().Before("*").Register("test:runs", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.RetentionRun); ok {
				_ = tx.AddError(broken)
			}
		}))
		_, err = leader.Purge(ctx, always)
		require.ErrorIs(t, err, broken)
		got = status(t, page)
		assert.Equal(t, models.RetentionFailed, got.State)
		assert.Contains(t, got.Reason, "no answer")
	})
}

// An older replica is named, also when it leads itself and so reports nothing.
func TestStatus_OlderReplica_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(40))
		node(t, db, "old-1", nil, 0)
		for range 2 {
			got := status(t, s)
			assert.Equal(t, models.RetentionWaiting, got.State)
			assert.Contains(t, got.Reason, `old-1 (version "v2.3.3")`)
			assert.Nil(t, got.WaitingUntil)
			_, err := s.Purge(context.Background(), always)
			require.ErrorIs(t, err, ErrOlderReplica)
		}
		require.NoError(t, db.Exec("DELETE FROM cluster_nodes").Error)
		purge(t, s)
		assert.Equal(t, models.RetentionIdle, status(t, s).State)
	})
}

// A replica that has lost the lease doesn't overwrite what the new leader says.
func TestStatus_FormerLeader_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		keep(db, logs, ptr(40))
		former, next := New(db, performance(35)), New(db, performance(35))
		former.SetNode("former")
		next.SetNode("next")
		former.reportRunning(ctx, always, "", "")
		assert.Equal(t, models.RetentionRunning, status(t, next).State)
		next.reportRunning(ctx, always, logs, models.RetentionDeleting)
		former.reportEnd(ctx, always, nil)
		former.reportEnd(ctx, never, errors.New("no answer"))
		got := status(t, former)
		assert.Equal(t, models.RetentionRunning, got.State)
		assert.Equal(t, "next", got.Node)
		stopping, cancel := context.WithCancel(ctx)
		cancel()
		next.reportEnd(stopping, never, context.Canceled)
		assert.Equal(t, models.RetentionIdle, status(t, former).State, "Studio stops: not a failure")
	})
}

// The lease ends during a pass, which then still goes through its other tasks. What
// the new leader has said meanwhile stays.
func TestStatus_LosesLeaseMidPass_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		for _, during := range []string{"settle", "batch", "report"} {
			s, _ := purger(t, db, nil)
			s.SetNode("former")
			for _, dataset := range models.RetentionDatasets {
				keep(db, dataset, ptr(40))
			}
			old(t, db, ago(50), 1)
			storeEvent(t, db, logs, ago(50), ago(50))
			next := New(db, performance(35))
			next.SetNode("next")
			leading := true
			lose := func() {
				if leading {
					leading = false
					next.reportEnd(ctx, always, ErrClock)
				}
			}
			wait := s.wait
			s.wait = func(ctx context.Context, d time.Duration) error {
				if during == "settle" && d == settleTime || during == "batch" && d < time.Second || during == "report" && d == reportTime+time.Second {
					lose()
				}
				return wait(ctx, d)
			}
			_, err := s.Purge(ctx, func() bool { return leading })
			require.NoError(t, err)
			require.False(t, leading, during)
			got := status(t, s)
			assert.Equal(t, "next", got.Node, during)
			assert.Equal(t, models.RetentionWaiting, got.State, during)
			for _, table := range []string{"llm_chat_records", "proxy_logs", "usage_daily_state", "usage_daily", "retention_status"} {
				require.NoError(t, db.Exec("DELETE FROM "+table).Error)
			}
		}
	})
}

// While chat records are added up, none is deleted yet, and the page says so. Days
// that wait are counted before the first pass too.
func TestStatus_Steps_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, chats, nil)
		keep(db, logs, ptr(40))
		assert.Nil(t, status(t, s).Totals, "chat records are kept")
		keep(db, chats, ptr(40))
		assert.Equal(t, &Totals{}, status(t, s).Totals)
		old(t, db, ago(52), 1)
		seal(t, s, ago(52)) // by an earlier pass, which deleted nothing yet
		sealedAgo(t, db, time.Hour)
		old(t, db, ago(50), 1)
		old(t, db, ago(45), 1)
		old(t, db, ago(39), 1)
		storeEvent(t, db, logs, ago(50), ago(50))
		assert.Equal(t, &Totals{Done: 1, Left: 10}, status(t, s).Totals)

		var steps []string
		wait := s.wait
		s.wait = func(ctx context.Context, d time.Duration) error {
			got := status(t, s)
			assert.Equal(t, models.RetentionRunning, got.State)
			if step := string(got.Dataset) + " " + got.Step; len(steps) == 0 || steps[len(steps)-1] != step {
				steps = append(steps, step)
			}
			return wait(ctx, d)
		}
		purge(t, s)
		assert.Equal(t, []string{"proxy_logs deleting", "llm_chat_records summarising", "llm_chat_records deleting",
			"llm_chat_records summarising", "llm_chat_records deleting"}, steps)
		got := status(t, s)
		assert.Equal(t, models.RetentionIdle, got.State)
		assert.Empty(t, got.Step+string(got.Dataset))
		assert.Equal(t, &Totals{Done: 3}, got.Totals)
	})
}

func TestPeriods_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := New(db, performance(35))
		inEffect := func() (out []*int) {
			t.Helper()
			periods, err := s.Periods(context.Background())
			require.NoError(t, err)
			for i, p := range periods {
				assert.Equal(t, models.RetentionDatasets[i], p.Dataset)
				out = append(out, p.InEffect)
			}
			return out
		}
		assert.Equal(t, []*int{nil, nil, nil}, inEffect())
		for _, dataset := range models.RetentionDatasets {
			keep(db, dataset, ptr(40))
		}
		assert.Equal(t, []*int{ptr(40), ptr(40), ptr(40)}, inEffect())
		s.conf = performance(50) // the minimum rises
		assert.Equal(t, []*int{ptr(51), ptr(51), ptr(40)}, inEffect())
		require.NoError(t, db.Exec("UPDATE retention_settings SET confirmed_at = NULL").Error)
		assert.Equal(t, []*int{ptr(51), ptr(51), nil}, inEffect(), "compliance events need a confirmation")
	})
}

func TestRemovedBefore_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		removed := func() map[models.RetentionDataset]string {
			t.Helper()
			before, err := s.RemovedBefore(context.Background())
			require.NoError(t, err)
			out := map[models.RetentionDataset]string{}
			for dataset, at := range before {
				out[dataset] = at.Format(time.RFC3339)
			}
			return out
		}
		for _, dataset := range models.RetentionDatasets {
			keep(db, dataset, ptr(41))
		}
		purge(t, s)
		assert.Empty(t, removed(), "nothing had expired")
		keep(db, logs, ptr(40)) // another cutoff, as a finished one isn't searched again

		old(t, db, ago(50), 2)
		old(t, db, ago(47), 1)
		old(t, db, ago(45), 1)
		seal(t, s, ago(50))
		seal(t, s, ago(47))
		seal(t, s, ago(45))
		sealedAgo(t, db, time.Hour)
		assert.Empty(t, removed(), "sealing removes nothing")
		require.NoError(t, db.Exec("UPDATE usage_daily_state SET records = 2 WHERE day = ?", ago(45)).Error)
		storeEvent(t, db, logs, ago(50), ago(50))
		purge(t, s) // the day whose count is wrong keeps its record
		want := map[models.RetentionDataset]string{chats: ago(46).Format(time.RFC3339), logs: ago(40).Format(time.RFC3339)}
		assert.Equal(t, want, removed())

		// A failure, and a longer period, don't bring anything back.
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Cutoff: ago(36), Method: models.RetentionBatch, StartedAt: time.Now(), Outcome: models.RetentionFailed}).Error)
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Cutoff: ago(90), Method: models.RetentionBatch, RowsRemoved: 1, StartedAt: time.Now(), Outcome: models.RetentionDone}).Error)
		off(db)
		assert.Equal(t, want, removed())
	})
}

func TestRuns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := New(db, performance(35))
		for i, dataset := range []models.RetentionDataset{logs, chats, logs} {
			require.NoError(t, db.Create(&models.RetentionRun{Dataset: dataset, Method: models.RetentionBatch, StartedAt: ago(3 - i), Outcome: models.RetentionDone}).Error)
		}
		ids := func(dataset models.RetentionDataset, limit int) (out []uint) {
			t.Helper()
			runs, err := s.Runs(ctx, dataset, limit)
			require.NoError(t, err)
			for _, r := range runs {
				out = append(out, r.ID)
			}
			return out
		}
		assert.Equal(t, []uint{3, 2, 1}, ids("", 10))
		assert.Equal(t, []uint{3, 2}, ids("", 2))
		assert.Equal(t, []uint{3, 1}, ids(logs, 10))
		_, err := s.Runs(ctx, "users", 10)
		require.ErrorIs(t, err, ErrInvalid)
		for _, limit := range []int{-1, 0, MaxRuns + 1} {
			_, err = s.Runs(ctx, logs, limit)
			require.ErrorIs(t, err, ErrInvalid, "%d", limit)
		}
	})
}

// A deletion that failed stays visible behind a later run that added late records.
func TestLastRuns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, chats, ptr(40))
		old(t, db, ago(50), 3)
		defer skipDeletes(t, db, "OLD.id = 2")()
		purge(t, s)
		assert.Equal(t, models.RetentionIdle, status(t, s).State, "the pass itself went on")
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: chats, Method: models.RetentionLate, StartedAt: time.Now().Add(time.Minute), Outcome: models.RetentionDone}).Error)
		last, err := s.LastRuns(context.Background(), chats)
		require.NoError(t, err)
		require.Len(t, last, 2)
		assert.Equal(t, models.RetentionLate, last[0].Method)
		assert.Equal(t, models.RetentionFailed, last[1].Outcome)
		assert.Contains(t, last[1].Error, "expired chat records that were not deleted: 1")
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			// There are none in fact: looking for one reads all the runs.
			require.NoError(t, db.Create(&models.RetentionRun{Dataset: dataset, Method: models.RetentionLate, StartedAt: time.Now(), Outcome: models.RetentionDone}).Error)
			last, err := s.LastRuns(context.Background(), dataset)
			require.NoError(t, err)
			assert.Empty(t, last, dataset)
		}
	})
}

// Doubt about the clock doesn't hold up late records, so without a period the
// status has nothing to say of it.
func TestStatus_OffWithClockInDoubt_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, c := purger(t, db, nil)
		keep(db, chats, ptr(40))
		old(t, db, ago(50), 3)
		purge(t, s)
		old(t, db, ago(50), 2) // late
		c.ahead += time.Hour   // the clock jumps
		_, err := s.Purge(ctx, always)
		require.ErrorIs(t, err, ErrClock)
		assert.Equal(t, models.RetentionWaiting, status(t, s).State)

		off(db)
		old(t, db, ago(50), 2)
		runs, err := s.Purge(ctx, always)
		require.ErrorIs(t, err, ErrClock)
		require.Len(t, runs, 1)
		assert.Equal(t, models.RetentionLate, runs[0].Method)
		assert.EqualValues(t, 2, runs[0].RowsRemoved)
		assert.Equal(t, models.RetentionDone, runs[0].Outcome)
		assert.Equal(t, Status{State: StatusOff}, status(t, s))
	})
}

// Late records are added to their days without a period too. When that waits or
// fails, the status says so next to "off".
func TestStatus_OffWithLeftover_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		off(db)
		now := time.Now().UTC()
		changed := now.Add(-10 * time.Minute)
		require.NoError(t, db.Exec("UPDATE retention_settings SET updated_at = ?", changed).Error)
		for _, c := range []struct {
			state string
			at    time.Time
			shown bool
		}{
			{models.RetentionWaiting, now, true},
			{models.RetentionFailed, now, true},
			{models.RetentionIdle, now, false},
			{models.RetentionRunning, now, false},
			{models.RetentionFailed, changed.Add(-time.Minute), false}, // of the period that was removed
		} {
			require.NoError(t, db.Save(&models.RetentionStatus{ID: 1, Node: "leader", State: c.state, Reason: "why", CheckedAt: c.at}).Error)
			got := status(t, s)
			assert.Equal(t, StatusOff, got.State)
			if c.shown {
				assert.Equal(t, "why", got.Reason, c.state)
				assert.Equal(t, "leader", got.Node)
			} else {
				assert.Equal(t, Status{State: StatusOff}, got, c.state)
			}
		}
		require.NoError(t, db.Exec("UPDATE retention_settings SET updated_at = ?", now.Add(-2*time.Hour)).Error)
		require.NoError(t, db.Save(&models.RetentionStatus{ID: 1, State: models.RetentionFailed, Reason: "why", CheckedAt: now.Add(-overdueAfter - time.Minute)}).Error)
		assert.Equal(t, Status{State: StatusOff}, status(t, s), "nobody has said so lately")
	})
}
