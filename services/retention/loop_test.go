package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	perf "github.com/TykTechnologies/midsommar/v2/services/performance"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// auditTrail keeps what is recorded.
type auditTrail struct {
	audit.Service
	mu      sync.Mutex
	records []models.AuditRecord
}

func (a *auditTrail) Record(_ context.Context, r *models.AuditRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = append(a.records, *r)
	return nil
}

func (a *auditTrail) service() audit.Service { return a }

// routes are the actions and data sets recorded since the last call.
func (a *auditTrail) routes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, r := range a.records {
		out = append(out, r.Action+": "+r.ResourceName)
	}
	a.records = nil
	return out
}

// lease is a replica's own: pkg/replicas is for the whole process.
type lease struct{ *cluster.Leadership }

func (l lease) OnLeading(fn func()) (remove func()) {
	l.OnChange(func(leading bool) {
		if leading {
			fn()
		}
	})
	return func() {}
}

// Of two replicas only the one that leads purges. When it stops, the other goes on
// as soon as it leads, and not only ten minutes later.
func TestPurge_TwoReplicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	type replica struct {
		*Service
		lease
		auditTrail
	}
	var replicas [2]*replica
	for i := range replicas {
		s, _ := purger(t, db, nil)
		replicas[i] = &replica{Service: s, lease: lease{cluster.NewLeadership(db, "test", fmt.Sprint("replica-", i),
			cluster.LeadershipOptions{TTL: 3 * time.Second, Renew: 200 * time.Millisecond})}}
	}
	keep(db, logs, ptr(40))
	expired := func() {
		require.NoError(t, db.CreateInBatches(ptr(slices.Repeat([]models.ProxyLog{{Model: gorm.Model{CreatedAt: ago(50)}, TimeStamp: ago(50)}}, deleteBatch+5)), 200).Error)
		old(t, db, ago(50), 3)
	}
	gone := func() bool {
		var events, records, open int64
		return errors.Join(
			db.Model(&models.ProxyLog{}).Count(&events).Error, db.Model(&models.LLMChatRecord{}).Count(&records).Error,
			db.Model(&models.RetentionRun{}).Where("outcome = ?", models.RetentionRunning).Count(&open).Error,
		) == nil && events+records+open == 0
	}
	expired()
	var stops [2]func()
	for i, r := range replicas {
		stops[i] = r.Service.Start(r.lease, r.service)
		defer stops[i]()
	}
	for _, r := range replicas {
		r.lease.Start()
		defer r.lease.Stop()
	}
	require.Eventually(t, gone, 20*time.Second, 20*time.Millisecond)
	first := 0
	if replicas[1].IsLeader() {
		first = 1
	}
	stops[first]()
	assert.Equal(t, []string{"Retention removed records: proxy_logs", "Retention removed records: llm_chat_records"}, replicas[first].routes())
	assert.Empty(t, replicas[1-first].routes(), "it doesn't lead")

	expired()
	time.Sleep(300 * time.Millisecond)
	assert.False(t, gone(), "the leader's purge was stopped, and the other doesn't lead")
	replicas[first].lease.Stop()
	require.Eventually(t, gone, 20*time.Second, 20*time.Millisecond)
	stops[1-first]()
	assert.Empty(t, replicas[first].routes())
	assert.Len(t, replicas[1-first].routes(), 2)
	var removed int64
	require.NoError(t, db.Model(&models.RetentionRun{}).Select("SUM(rows_removed)").Scan(&removed).Error)
	assert.EqualValues(t, 2*(deleteBatch+5+3), removed)
}

// alone always leads.
type alone struct{}

func (alone) IsLeader() bool                   { return true }
func (alone) OnLeading(func()) (remove func()) { return func() {} }

// A replica that goes on leading purges again and again.
func TestPurge_Again_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		assert.Equal(t, 10*time.Minute, s.every)
		s.every = 100 * time.Millisecond
		keep(db, logs, ptr(40))
		defer s.Start(alone{}, (&auditTrail{}).service)()
		for range 3 {
			storeEvent(t, db, logs, ago(50), ago(50))
			require.Eventually(t, func() bool {
				nextDay(s) // each time: the pass before can still be about to finish
				var n int64
				return db.Model(&models.ProxyLog{}).Count(&n).Error == nil && n == 0
			}, 10*time.Second, 20*time.Millisecond)
		}
	})
}

// standby never leads.
type standby struct{ alone }

func (standby) IsLeader() bool { return false }

// The loop also checks the clock while another replica leads.
func TestStart_StandbyChecksClock_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _, _ := lookedLate(t, db, time.Hour)
		defer s.Start(standby{}, (&auditTrail{}).service)()
		assert.Eventually(t, func() bool {
			s.watch.mu.Lock()
			defer s.watch.mu.Unlock()
			return s.watch.logged != ""
		}, 10*time.Second, 10*time.Millisecond)
	})
}

// stop cuts off the pass that runs, and returns when it has ended: its run is
// stored and audited, and nothing more is deleted.
func TestPurge_StopsMidPass_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(40))
		require.NoError(t, db.CreateInBatches(ptr(slices.Repeat([]models.ProxyLog{{Model: gorm.Model{CreatedAt: ago(50)}, TimeStamp: ago(50)}}, 3*deleteBatch)), 200).Error)
		pausing := make(chan struct{}, 10)
		s.wait = func(ctx context.Context, _ time.Duration) error {
			pausing <- struct{}{}
			return sleep(ctx, 3*time.Second)
		}
		trail := &auditTrail{}
		stop := s.Start(alone{}, trail.service)
		<-pausing
		began := time.Now()
		stop()
		assert.Less(t, time.Since(began), 2*time.Second)
		assert.Equal(t, []result{{logs, models.RetentionBatch, deleteBatch, models.RetentionStopped}}, storedRuns(t, db))
		assert.Len(t, trail.routes(), 1)
		time.Sleep(4 * time.Second)
		assert.EqualValues(t, 2*deleteBatch, count(t, db, &models.ProxyLog{}))
	})
}

// node registers a replica, seen that long ago.
func node(t *testing.T, db *gorm.DB, id string, format *int, seen time.Duration) {
	t.Helper()
	require.NoError(t, db.Save(&models.ClusterNode{NodeID: id, Version: "v2.3.3", PolicyFormat: format, LastSeen: time.Now().UTC().Add(-seen)}).Error)
}

// While a replica runs that doesn't read the summaries, nothing is sealed, moved
// or deleted. Once it is gone, the next pass goes on.
func TestPurge_OlderReplica_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, c := purger(t, db, nil)
		keep(db, logs, ptr(40))
		old(t, db, ago(60), 2)
		purge(t, s) // so that there is a sealed day, and late records for it
		require.NoError(t, db.Exec("DELETE FROM retention_runs").Error)
		old(t, db, ago(60), 1)
		old(t, db, ago(50), 2)
		storeEvent(t, db, logs, ago(50), ago(50))
		nextDay(s)
		untouched := func() {
			t.Helper()
			assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))
			assert.EqualValues(t, 1, count(t, db, &models.ProxyLog{}))
			assert.EqualValues(t, 1, count(t, db, &models.UsageDailyState{}))
			assert.Empty(t, storedRuns(t, db))
		}
		node(t, db, "new", ptr(1), 0)
		node(t, db, "old-2", nil, 0)
		node(t, db, "old-1", nil, 0)
		for range 2 {
			runs, err := s.Purge(ctx, always)
			require.ErrorIs(t, err, ErrOlderReplica)
			assert.ErrorContains(t, err, `old-1 (version "v2.3.3"), old-2 (version "v2.3.3")`)
			assert.Empty(t, runs)
			untouched()
		}

		// It can't be told whether there is one.
		broken := errors.New("no answer")
		require.NoError(t, db.Callback().Query().Before("*").Register("test:nodes", func(tx *gorm.DB) {
			if tx.Statement.Table == "cluster_nodes" || strings.Contains(fmt.Sprintf("%T", tx.Statement.Model), "ClusterNode") {
				_ = tx.AddError(broken)
			}
		}))
		_, err := s.Purge(ctx, always)
		require.ErrorIs(t, err, broken)
		untouched()
		require.NoError(t, db.Callback().Query().Remove("test:nodes"))

		// A dead one doesn't count.
		node(t, db, "old-1", nil, cluster.LivenessWindow+5*time.Second)
		require.NoError(t, db.Delete(&models.ClusterNode{NodeID: "old-2"}).Error)
		purge(t, s)
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
		assert.Zero(t, count(t, db, &models.ProxyLog{}))

		// One that starts during a pass stops it.
		old(t, db, ago(45), 3*deleteBatch)
		old(t, db, ago(60), 1) // late: it isn't moved either
		wait := s.wait
		s.wait = func(ctx context.Context, d time.Duration) error {
			if d < time.Second {
				node(t, db, "old-3", nil, 0)
				c.uptime += askReplicas
			}
			return wait(ctx, d)
		}
		runs := purge(t, s)
		assert.Equal(t, result{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}, results(runs)[0])
		assert.EqualValues(t, 2*deleteBatch, left(t, db, ago(45)))
		assert.EqualValues(t, 1, left(t, db, ago(60)))

		// So does a search that fails during a pass.
		require.NoError(t, db.Delete(&models.ClusterNode{NodeID: "old-3"}).Error)
		failing := false
		require.NoError(t, db.Callback().Query().Before("*").Register("test:nodes", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Model.(*models.ClusterNode); ok && failing {
				_ = tx.AddError(broken)
			}
		}))
		s.wait = func(ctx context.Context, d time.Duration) error {
			failing = true
			c.uptime += askReplicas
			return wait(ctx, d)
		}
		runs = purge(t, s)
		assert.Equal(t, result{chats, models.RetentionBatch, deleteBatch, models.RetentionStopped}, results(runs)[0])
		assert.EqualValues(t, deleteBatch, left(t, db, ago(45)))
		assert.EqualValues(t, 1, left(t, db, ago(60)))

		// Without all that, it is moved.
		require.NoError(t, db.Callback().Query().Remove("test:nodes"))
		s.wait = wait
		purge(t, s)
		assert.Zero(t, left(t, db, ago(60)))
	})
}

// A leader that has just lost the lease stores how its run ended, between the two
// statements that would close it.
func TestPurge_EndedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, chats, nil)
		run := models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: 5, Outcome: models.RetentionRunning}
		require.NoError(t, db.Create(&run).Error)
		pool, err := db.DB()
		require.NoError(t, err)
		ended := 0
		require.NoError(t, db.Callback().Query().After("*").Register("test:ended", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.RetentionRun); ok && ended == 0 {
				ended++
				_, err := pool.Exec(fmt.Sprintf("UPDATE retention_runs SET outcome = '%s' WHERE id = %d", models.RetentionStopped, run.ID))
				assert.NoError(t, err)
			}
		}))
		assert.Empty(t, purge(t, s))
		require.Equal(t, 1, ended)
		assert.Equal(t, []result{{logs, models.RetentionBatch, 5, models.RetentionStopped}}, storedRuns(t, db))
	})
}

// It removes one more batch instead: that is in the run that is returned.
func TestPurge_RemovesMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		keep(db, chats, nil)
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, Outcome: models.RetentionRunning}).Error)
		pool, err := db.DB()
		require.NoError(t, err)
		looked := false
		require.NoError(t, db.Callback().Query().After("*").Register("test:removes", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]models.RetentionRun); ok && !looked {
				looked = true
				_, err := pool.Exec("UPDATE retention_runs SET rows_removed = 7")
				assert.NoError(t, err)
			}
		}))
		assert.Equal(t, []result{{logs, models.RetentionBatch, 7, models.RetentionInterrupted}}, results(purge(t, s)))
	})
}

// When that can't be read, the run stays open, and the next pass returns it.
func TestPurge_ClosedOnlyWhenRead_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: 5, Outcome: models.RetentionRunning}).Error)
		broken := errors.New("no answer")
		failed := false
		require.NoError(t, db.Callback().Query().Before("*").Register("test:unread", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*models.RetentionRun); ok && !failed {
				failed = true
				_ = tx.AddError(broken)
			}
		}))
		runs, err := s.Purge(context.Background(), always)
		require.ErrorIs(t, err, broken)
		assert.Empty(t, runs)
		assert.Equal(t, []result{{logs, models.RetentionBatch, 5, models.RetentionRunning}}, storedRuns(t, db))
		want := []result{{logs, models.RetentionBatch, 5, models.RetentionInterrupted}}
		assert.Equal(t, want, results(purge(t, s)))
		assert.Equal(t, want, storedRuns(t, db))
	})
}

// The run of a crash is closed by then, so it is returned also when nothing may be
// deleted: it would never get its audit record.
func TestPurge_InterruptedThenHeld(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, c := purger(t, db, nil)
	crashed := func() {
		require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: 5, Outcome: models.RetentionRunning}).Error)
	}
	want := []result{{logs, models.RetentionBatch, 5, models.RetentionInterrupted}}
	crashed()
	node(t, db, "old", nil, 0)
	runs, err := s.Purge(context.Background(), always)
	require.ErrorIs(t, err, ErrOlderReplica)
	assert.Equal(t, want, results(runs))

	crashed()
	require.NoError(t, db.Delete(&models.ClusterNode{NodeID: "old"}).Error)
	c.ahead += time.Hour
	runs, err = s.Purge(context.Background(), always)
	require.ErrorIs(t, err, ErrClock)
	assert.Equal(t, want, results(runs))
}

// With everything kept, older replicas don't matter, and nothing is logged.
func TestPurge_OlderReplicaKeepsNothingUp(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	keep(db, chats, nil)
	node(t, db, "old", nil, 0)
	assert.Empty(t, purge(t, s))
	assert.Empty(t, s.watch.older)
}

// A pass whose look for the newest record fails deletes nothing.
func TestPurge_SearchFails_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		s.watch = newClockWatch(s.clock())
		keep(db, logs, ptr(40))
		old(t, db, ago(50), 2)
		storeEvent(t, db, logs, ago(50), ago(50))
		broken := errors.New("no answer")
		require.NoError(t, db.Callback().Query().Before("*").Register("test:newest", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Model.(*models.ComplianceEvent); ok {
				_ = tx.AddError(broken)
			}
		}))
		runs, err := s.Purge(context.Background(), always)
		require.ErrorIs(t, err, broken)
		assert.Empty(t, runs)
		assert.EqualValues(t, 2, count(t, db, &models.LLMChatRecord{}))
		assert.EqualValues(t, 1, count(t, db, &models.ProxyLog{}))
		assert.Zero(t, count(t, db, &models.UsageDailyState{}))
	})
}

// Studio starts with a clock 40 days ahead, and has stored records in all the
// tables before the first pass: that still deletes nothing.
func TestPurge_StartsAhead_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		notAtMidnight()
		s, _ := startStudio(t, db, 0)
		keep(db, logs, ptr(40))
		keep(db, compliance, ptr(40))
		// The database's clock can't be moved, so the records are.
		old(t, db, ago(41), 2)
		time.Sleep(5 * time.Millisecond)
		now := time.Now()
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			storeEvent(t, db, dataset, ago(41), ago(41))
			storeEvent(t, db, dataset, now, now)
		}
		store(t, db, record(now))
		runs, err := s.Purge(context.Background(), always)
		require.ErrorIs(t, err, ErrClock)
		assert.Empty(t, runs)
		assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))
		assert.EqualValues(t, 2, count(t, db, &models.ProxyLog{}))
		assert.EqualValues(t, 2, count(t, db, &models.ComplianceEvent{}))
	})
}

// There is one audit record for what was removed and for a new failure, none for
// one that repeats itself or for a pass without anything to do.
func TestPurge_Audit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		trail := &auditTrail{}
		pass := func() { s.runPass(context.Background(), always, trail.service) }
		keep(db, logs, ptr(40))
		pass()
		assert.Empty(t, trail.routes())

		storeEvent(t, db, logs, ago(50), ago(50))
		nextDay(s)
		pass()
		require.Len(t, trail.records, 1)
		r := trail.records[0]
		var run models.RetentionRun
		require.NoError(t, db.Last(&run).Error)
		assert.Equal(t, fmt.Sprint("retention-run-", run.ID), r.RequestID)
		assert.Equal(t, fmt.Sprint(run.ID), r.ResourceID)
		assert.Equal(t, "system", r.UserEmail)
		assert.Equal(t, 200, r.Status)
		var diff map[string]any
		require.NoError(t, json.Unmarshal([]byte(r.Diff), &diff))
		assert.EqualValues(t, 1, diff["rows_removed"])
		assert.Equal(t, "proxy_logs", diff["dataset"])
		assert.Equal(t, "done", diff["outcome"])
		assert.Equal(t, ago(40).Format(time.RFC3339), diff["cutoff"])
		trail.routes()
		pass()
		assert.Empty(t, trail.routes(), "nothing to do")

		old(t, db, ago(50), 9)
		setLastID(t, db, 2)
		for i := range 3 {
			pass()
			if i > 0 {
				assert.Empty(t, trail.routes(), "the same failure")
				continue
			}
			require.Len(t, trail.records, 1)
			assert.Equal(t, 500, trail.records[0].Status)
			assert.Contains(t, trail.records[0].Error, "the last id given out is 2,")
			assert.Equal(t, []string{"Retention failed: llm_chat_records"}, trail.routes())
		}

		// What a crash left has no record yet; without a removal it needs none.
		keep(db, chats, nil)
		for _, n := range []int64{0, 5} {
			require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: n, Outcome: models.RetentionRunning}).Error)
		}
		pass()
		require.Len(t, trail.records, 1)
		assert.Contains(t, string(trail.records[0].Diff), `"outcome":"interrupted"`)
		assert.Contains(t, string(trail.records[0].Diff), `"rows_removed":5`)

		s.runPass(context.Background(), always, func() audit.Service { return nil }) // before there is a trail
	})
}

func TestPurge_Metrics(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := metrics.Init()
	s, c := purger(t, db, nil)
	pass := func() { s.runPass(context.Background(), always, func() audit.Service { return nil }) }
	metric := func(name string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		found := regexp.MustCompile(`(?m)^` + name + ` (\S+)$`).FindStringSubmatch(rec.Body.String())
		if found == nil {
			return ""
		}
		return found[1]
	}
	const (
		removed  = `aistudio_retention_rows_removed_total\{dataset="proxy_logs".*\}`
		took     = `aistudio_retention_run_seconds_count\{dataset="proxy_logs",method="batch".*outcome="%s"\}`
		failures = `aistudio_retention_failures_total\{dataset="%s".*\}`
	)
	keep(db, logs, ptr(40))
	for range 3 {
		storeEvent(t, db, logs, ago(50), ago(50))
	}
	// Of a process that crashed before it counted them.
	require.NoError(t, db.Create(&models.RetentionRun{Dataset: logs, Method: models.RetentionBatch, RowsRemoved: 100, Outcome: models.RetentionRunning}).Error)
	pass()
	assert.Equal(t, "103", metric(removed))
	assert.Equal(t, "1", metric(fmt.Sprintf(took, "done")))
	assert.Empty(t, metric(fmt.Sprintf(took, models.RetentionInterrupted)), "it isn't known how long the crashed one took")
	pass()
	assert.Equal(t, "1", metric(fmt.Sprintf(took, "done")), "nothing was due")
	assert.Empty(t, metric(fmt.Sprintf(failures, ".*")))

	old(t, db, ago(50), 9)
	setLastID(t, db, 2)
	pass()
	pass()
	assert.Equal(t, "2", metric(fmt.Sprintf(failures, "llm_chat_records")), "also when it repeats itself")

	node(t, db, "old", nil, 0)
	pass()
	assert.Empty(t, metric(fmt.Sprintf(failures, wholePass)), "waiting for an upgrade is no failure")
	require.NoError(t, db.Delete(&models.ClusterNode{NodeID: "old"}).Error)

	// Nor is it one that Studio stops.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.runPass(ctx, always, func() audit.Service { return nil })
	assert.Empty(t, metric(fmt.Sprintf(failures, wholePass)))

	// A hold because of the clock counts when it starts or has another reason.
	held := func(want string, why string) {
		t.Helper()
		for range 3 {
			pass()
			assert.Equal(t, want, metric(fmt.Sprintf(failures, wholePass)), why)
			c.run(10 * time.Minute)
		}
	}
	c.ahead += time.Hour
	held("1", "one hold")
	c.ahead += 2 * time.Hour
	held("2", "another jump")
	c.run(clockHold)
	pass()
	assert.Equal(t, "2", metric(fmt.Sprintf(failures, wholePass)), "the hold is over")
	c.ahead += time.Hour
	held("3", "a new hold")

	require.NoError(t, db.Exec("DROP TABLE cluster_nodes").Error)
	pass()
	pass()
	assert.Equal(t, "5", metric(fmt.Sprintf(failures, wholePass)), "each failed pass")
}

// A doubt when Studio starts is logged at once, but is a failure only when it keeps
// something from being deleted.
func TestPurge_MetricsOfDoubtAtStart(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := metrics.Init()
	s, _, _ := lookedLate(t, db, time.Hour)
	failures := func(leads func() bool) bool {
		s.runPass(context.Background(), leads, func() audit.Service { return nil })
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return regexp.MustCompile(`(?m)^aistudio_retention_failures_total\{dataset="all".*\} 1$`).MatchString(rec.Body.String())
	}
	assert.False(t, failures(always), "everything is kept")
	assert.NotEmpty(t, s.watch.logged)
	keep(db, logs, ptr(40))
	assert.False(t, failures(never), "another replica leads")
	for range 2 {
		assert.True(t, failures(always), "once")
	}
}

// rollups are the hours that the spend anomalies and the performance pages show.
func rollups(t *testing.T, db *gorm.DB, from time.Time) map[string]string {
	t.Helper()
	out := map[string]string{}
	add := func(key string, row any) {
		b, err := json.Marshal(row)
		require.NoError(t, err)
		out[key] = string(b)
	}
	var spend []models.SpendRollupHour
	require.NoError(t, db.Where("hour >= ?", from).Find(&spend).Error)
	for _, r := range spend {
		r.UpdatedAt, r.Hour = time.Time{}, r.Hour.UTC()
		add(fmt.Sprint("spend ", r.ScopeType, r.ScopeID, r.Currency, r.Hour), r)
	}
	var hours []models.PerformanceRollupHour
	require.NoError(t, db.Where("hour >= ?", from).Find(&hours).Error)
	for _, r := range hours {
		r.UpdatedAt, r.Hour = time.Time{}, r.Hour.UTC()
		add(fmt.Sprint("performance ", r.LLMID, r.Model, r.Streaming, r.Hour), r)
	}
	return out
}

// The rollers show the same figures after a purge with the shortest periods, also
// when they start again from nothing, and when records come late for a day that is
// gone. (Budgets: TestBudgetUsageTracker_AfterPurge in grpc.)
func TestPurge_ConsumersUnaffected_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(36))
		for d := range 60 {
			at := time.Now().UTC().AddDate(0, 0, -d).Add(-90 * time.Minute)
			r := record(at)
			r.CreatedAt, r.TotalTimeMS = at, 100+d
			store(t, db, r)
			require.NoError(t, db.Create(&models.ProxyLog{Model: gorm.Model{CreatedAt: at}, TimeStamp: at, LLMID: 3, AppID: 7, ResponseCode: 500}).Error)
		}
		// An hour less than the rollers keep, as time goes on.
		from := time.Now().UTC().Truncate(time.Hour).Add(-spendanomaly.RollupRetention + time.Hour)
		type rollers struct {
			spend *spendanomaly.Roller
			perf  *perf.Roller
		}
		start := func() rollers { return rollers{spendanomaly.NewRoller(db), perf.NewRoller(db, performance(35))} }
		roll := func(r rollers) map[string]string {
			t.Helper()
			require.NoError(t, r.spend.CatchUp(ctx))
			require.NoError(t, r.perf.CatchUp(ctx))
			return rollups(t, db, from)
		}
		running := start()
		before := roll(running)
		require.Greater(t, len(before), 5*30)

		var due int64
		require.NoError(t, db.Model(&models.ProxyLog{}).Where("time_stamp < ?", ago(36)).Count(&due).Error)
		require.Positive(t, due)
		assert.Equal(t, []result{{logs, models.RetentionBatch, due, models.RetentionDone}, {chats, models.RetentionBatch, due, models.RetentionDone}}, results(purge(t, s)))
		assert.Equal(t, before, roll(running))
		for _, table := range []string{"spend_rollup_hours", "spend_anomaly_state", "performance_rollup_hours", "performance_router_hours", "performance_rollup_state"} {
			require.NoError(t, db.Exec("DELETE FROM "+table).Error)
		}
		again := start()
		assert.Equal(t, before, roll(again), "built again from what is left")

		// Late, for a day that is gone.
		late := record(ago(50).Add(5 * time.Hour))
		late.CreatedAt = time.Now()
		store(t, db, late)
		storeEvent(t, db, logs, ago(50), time.Now())
		for _, r := range []rollers{running, again, start()} {
			assert.Equal(t, before, roll(r))
		}
		purge(t, s)
		assert.Equal(t, before, roll(again))
	})
}

// The cost per repository is the same after a pass.
func TestPurge_Repositories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		for i, day := range []int{60, 60, 50, 37, 36, 2} {
			r := record(ago(day).Add(time.Hour))
			r.CreatedAt, r.Cost = r.TimeStamp, float64(10*(i+1))
			if i != 1 {
				r = inRepository(t, db, uint(i%2+1), r)
			}
			store(t, db, r)
		}
		report := func() []models.RepositoryUsage {
			t.Helper()
			rows, err := models.RepositoryUsages(db, ago(70), ago(-1), 100)
			require.NoError(t, err)
			return rows
		}
		before := report()
		require.Len(t, before, 2)
		assert.Equal(t, []result{{chats, models.RetentionBatch, 4, models.RetentionDone}}, results(purge(t, s)))
		assert.EqualValues(t, 2, count(t, db, &models.LLMChatRecord{}))
		assert.Equal(t, before, report())
	})
}
