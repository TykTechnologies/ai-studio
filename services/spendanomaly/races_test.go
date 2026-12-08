package spendanomaly

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pauseFirstOutboxWrite holds the first transaction that writes an outbox
// row at that write, after it has saved the anomaly and before it commits.
// held is closed once it is paused; release lets it go on.
func pauseFirstOutboxWrite(t *testing.T, db *gorm.DB) (held <-chan struct{}, release func()) {
	t.Helper()
	h, r := make(chan struct{}), make(chan struct{})
	var once sync.Once
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:pause_outbox", func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "spend_anomaly_outbox" {
			once.Do(func() {
				close(h)
				<-r
			})
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:pause_outbox") })
	return h, func() { close(r) }
}

// race runs first until it is paused inside its transaction with the
// anomaly written, starts second, gives it time to reach the anomaly, then
// lets first commit. It returns both errors.
func race(t *testing.T, db *gorm.DB, first, second func() error) (error, error) {
	t.Helper()
	held, release := pauseFirstOutboxWrite(t, db)
	firstErr := make(chan error, 1)
	go func() { firstErr <- first() }()
	select {
	case <-held:
	case err := <-firstErr:
		t.Fatalf("first writer finished without writing an event: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("first writer never reached its outbox write")
	}
	secondErr := make(chan error, 1)
	go func() { secondErr <- second() }()
	time.Sleep(300 * time.Millisecond)
	release()
	e1 := pgtest.Within(t, 15*time.Second, "first writer", func() error { return <-firstErr })
	e2 := pgtest.Within(t, 15*time.Second, "second writer", func() error { return <-secondErr })
	return e1, e2
}

func resolvedRows(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("topic = ?", TopicResolved).Count(&n).Error)
	return n
}

// An administrator's Resolve committing while a run counts an in-band window
// for the same anomaly: the run sees it resolved and leaves it alone. Without
// the row lock the run's save set it back to open after the resolved event.
func TestResolveRacingApplyInBand_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		admin, _ := newTestStore(db)
		a := openOne(t, admin, db)
		sched, _ := newTestStore(db)
		ctx := context.Background()
		h := t0.Add(time.Hour)

		errResolve, errApply := race(t, db,
			func() error { _, err := admin.Resolve(ctx, a.ID, 1, "known batch job"); return err },
			func() error { return sched.Apply(ctx, hourly(h, nil, inBand(app7, hourWindow(h)))) },
		)
		require.NoError(t, errResolve)
		require.NoError(t, errApply)

		got := status(t, db, a.ID)
		assert.Equal(t, models.SpendAnomalyStatusResolved, got.Status)
		assert.Equal(t, models.SpendResolveManual, got.ResolveReason)
		assert.Zero(t, got.InBandCount, "the run skipped the resolved anomaly")
		assert.Equal(t, []string{TopicOpened, TopicResolved}, topics(outbox(t, db)))
	})
}

// The deletion subscriber and the sweep resolving the same removed scope at
// once give one resolve and one cost.anomaly.resolved event.
func TestDeletionRacingSweep_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		sub, _ := newTestStore(db)
		gone := Scope{Type: ScopeApp, ID: 998, Name: "deleted app"} // no App row
		id := openFor(t, sub, db, gone)
		sweep, _ := newTestStore(db)
		ctx := context.Background()

		var nSub, nSweep int
		errSub, errSweep := race(t, db,
			func() (err error) { nSub, err = sub.ResolveScopeRemoved(ctx, gone.Key()); return err },
			func() (err error) { nSweep, err = sweep.SweepRemovedScopes(ctx); return err },
		)
		require.NoError(t, errSub)
		require.NoError(t, errSweep)

		assert.Equal(t, 1, nSub)
		assert.Zero(t, nSweep, "the sweep skipped the anomaly the subscriber resolved")
		assert.Equal(t, models.SpendResolveScopeRemoved, status(t, db, id).ResolveReason)
		assert.Equal(t, int64(1), resolvedRows(t, db))
	})
}

// An Acknowledge committing while a run escalates the same anomaly: the run
// keeps the acknowledgement. Without the row lock its save wrote status open
// over it.
func TestAcknowledgeRacingEscalation_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		admin, _ := newTestStore(db)
		a := openOne(t, admin, db)
		sched, _ := newTestStore(db)
		ctx := context.Background()
		h := t0.Add(time.Hour)

		errAck, errApply := race(t, db,
			func() error { _, err := admin.Acknowledge(ctx, a.ID, 1, "looking"); return err },
			func() error {
				return sched.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 30000)}))
			},
		)
		require.NoError(t, errAck)
		require.NoError(t, errApply)

		got := status(t, db, a.ID)
		assert.Equal(t, models.SpendAnomalyStatusAcknowledged, got.Status)
		assert.Equal(t, 30000.0, got.LastAlertedExcess, "the escalation is kept too")
		assert.Equal(t, []string{TopicOpened, TopicStatusChanged, TopicEscalated}, topics(outbox(t, db)))
	})
}

// Apply takes its anomaly locks in id order, as the sweeps, the deletion
// subscriber and the mute resolver do, so it cannot deadlock with them
// (40P01). A locker holds App 7's EUR anomaly (the lower id) and then wants
// the USD one while Apply runs: a batched in-band lookup after the
// candidates' locks deadlocked here, and so did candidates locked in their
// own order.
func TestApplyLocksInIDOrder_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("SQLite serialises writers")
		}
		other := Scope{Type: ScopeApp, ID: 8, Name: "Other"}
		h := t0.Add(time.Hour)
		eurAt := func(win Window, excess float64) Candidate {
			c := breach(app7, TypeHourly, win, excess)
			c.Currency = "EUR"
			return c
		}
		cases := map[string]RunResult{
			"candidate then in-band": hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 30000)},
				inBand(other, hourWindow(h))),
			"candidates against id order": hourly(h, []Candidate{
				breach(app7, TypeHourly, hourWindow(h), 30000), eurAt(hourWindow(h), 30000)}),
		}
		for name, run := range cases {
			t.Run(name, func(t *testing.T) {
				require.NoError(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&models.SpendAnomaly{}).Error)
				require.NoError(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&models.SpendAnomalyOutbox{}).Error)
				s, _ := newTestStore(db)
				ctx := context.Background()
				require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{eurAt(hourWindow(t0), 10000)})))
				require.NoError(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
				all := anomalies(t, db)
				require.Len(t, all, 2)
				require.Equal(t, "EUR", all[0].Currency, "EUR has the lower id")
				low, high := all[0].ID, all[1].ID

				locker := db.Begin()
				defer locker.Rollback()
				var a models.SpendAnomaly
				require.NoError(t, locker.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&a, low).Error)

				done := make(chan error, 1)
				go func() { done <- s.Apply(ctx, run) }()
				// Let Apply take what it can and wait (or finish).
				waitBlockedOrDone(t, db, done)

				var b models.SpendAnomaly
				errLocker := locker.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&b, high).Error
				if errLocker == nil {
					errLocker = locker.Commit().Error
				}
				errApply := pgtest.Within(t, 15*time.Second, "Apply", func() error { return <-done })
				assert.NoError(t, errLocker)
				assert.NoError(t, errApply)
			})
		}
	})
}

// waitBlockedOrDone waits until a session of the test database waits for a
// row lock, or done has a result (which it puts back).
func waitBlockedOrDone(t *testing.T, db *gorm.DB, done chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			done <- err
			return
		default:
		}
		var n int64
		require.NoError(t, db.Raw("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n).Error)
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("Apply neither finished nor waited for a lock")
}
