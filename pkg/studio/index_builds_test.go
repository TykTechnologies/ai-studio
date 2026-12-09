//go:build !enterprise

package studio

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// fakeLeader is a lease the test hands over by hand.
type fakeLeader struct {
	mu        sync.Mutex
	leading   bool
	listeners []func(bool)
}

func (f *fakeLeader) IsLeader() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leading
}

func (f *fakeLeader) OnChange(fn func(bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listeners = append(f.listeners, fn)
}

func (f *fakeLeader) set(leading bool) {
	f.mu.Lock()
	f.leading = leading
	fns := append([]func(bool){}, f.listeners...)
	f.mu.Unlock()
	for _, fn := range fns {
		fn(leading)
	}
}

func windowIndexExists(t *testing.T, db *gorm.DB) bool {
	t.Helper()
	if db.Dialector.Name() == "postgres" {
		var valid []bool
		require.NoError(t, db.Raw(`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = ? AND n.nspname = current_schema()`,
			models.ProxyLogWindowIndex).Scan(&valid).Error)
		return len(valid) == 1 && valid[0]
	}
	var n int
	require.NoError(t, db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", models.ProxyLogWindowIndex).Scan(&n).Error)
	return n == 1
}

// A replica that does not lead builds nothing; it builds once it gains the
// lease, then is done.
func TestConcurrentIndexBuilds_WaitForLeadership(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	leader := &fakeLeader{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConcurrentIndexBuilds(t.Context(), db, leader)
	}()

	time.Sleep(100 * time.Millisecond)
	assert.False(t, windowIndexExists(t, db), "not the leader: nothing built")
	leader.set(true)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the builds did not run after gaining the lease")
	}
	assert.True(t, windowIndexExists(t, db))
}

// Stopping before leading ends the wait without building.
func TestConcurrentIndexBuilds_StopWhileWaiting(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConcurrentIndexBuilds(ctx, db, &fakeLeader{})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	assert.False(t, windowIndexExists(t, db))
}

// replicaPool opens another pool on db's schema, as another Studio replica
// sharing the database would.
func replicaPool(t *testing.T, db *gorm.DB) *gorm.DB {
	t.Helper()
	var schema string
	require.NoError(t, db.Raw("SELECT current_schema()").Scan(&schema).Error)
	u, err := url.Parse(pgtest.DSN(t))
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	other, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := other.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { sqlDB.Close() })
	return other
}

// Two replicas starting together on Postgres: the one holding the leader
// lease builds the index; the other neither builds it nor drops the build
// in progress.
func TestConcurrentIndexBuilds_TwoReplicasStartingTogether(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - g * interval '1 second', 200 FROM generate_series(1, 300000) g`).Error)
	pools := []*gorm.DB{db, replicaPool(t, db)}

	// Every CREATE INDEX on proxy_logs shows in pg_stat_progress_create_index
	// under the pid running it.
	watcher := replicaPool(t, db)
	var watchMu sync.Mutex
	builders := map[int]bool{}
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for {
			select {
			case <-stopWatch:
				return
			default:
			}
			var pids []int
			watcher.Raw(`SELECT pid FROM pg_stat_progress_create_index WHERE relid = to_regclass('proxy_logs')`).Scan(&pids)
			watchMu.Lock()
			for _, p := range pids {
				builders[p] = true
			}
			watchMu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for i, pool := range pools {
		l := cluster.NewLeadership(pool, cluster.LeaderLease, []string{"a", "b"}[i], cluster.LeadershipOptions{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Start()
			runConcurrentIndexBuilds(ctx, pool, l)
		}()
		t.Cleanup(l.Stop)
	}

	require.Eventually(t, func() bool { return windowIndexExists(t, db) }, 2*time.Minute, 50*time.Millisecond)
	// The replica that does not lead is still waiting for the lease;
	// stopping ends its wait.
	cancel()
	wg.Wait()
	close(stopWatch)
	<-watchDone

	watchMu.Lock()
	defer watchMu.Unlock()
	assert.LessOrEqual(t, len(builders), 1, "one replica built the index")
	assert.True(t, windowIndexExists(t, db))
}

// The default deployment, one Studio on Postgres: its own lease is the
// leader lease (cluster.NewLeadership in New, for every full Studio: CE and
// Enterprise builds and embedders alike), so it builds. Restarted after a
// crash, it waits for its dead predecessor's lease to lapse, then builds.
func TestConcurrentIndexBuilds_SingleReplica(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	// A predecessor that died holding the lease for two more seconds.
	require.NoError(t, db.Create(&models.ClusterLease{Name: cluster.LeaderLease, Holder: "dead-predecessor",
		ExpiresAt: time.Now().Add(2 * time.Second)}).Error)

	l := cluster.NewLeadership(db, cluster.LeaderLease, "me", cluster.LeadershipOptions{TTL: 3 * time.Second, Renew: 200 * time.Millisecond})
	l.Start()
	t.Cleanup(l.Stop)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConcurrentIndexBuilds(t.Context(), db, l)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("a lone replica never built the index")
	}
	assert.True(t, windowIndexExists(t, db))
}

// The leader dies mid-build: its build is cancelled and leaves an INVALID
// index; the replica that takes the lease over drops it and builds it.
func TestConcurrentIndexBuilds_LeaderDiesMidBuild(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - g * interval '1 second', 200 FROM generate_series(1, 800000) g`).Error)
	other := replicaPool(t, db)
	opts := cluster.LeadershipOptions{TTL: 3 * time.Second, Renew: 200 * time.Millisecond}

	a := cluster.NewLeadership(db, cluster.LeaderLease, "a", opts)
	a.Start()
	require.True(t, a.IsLeader())
	aCtx, killA := context.WithCancel(t.Context())
	aDone := make(chan struct{})
	go func() {
		defer close(aDone)
		runConcurrentIndexBuilds(aCtx, db, a)
	}()
	b := cluster.NewLeadership(other, cluster.LeaderLease, "b", opts)
	b.Start()
	t.Cleanup(b.Stop)
	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		runConcurrentIndexBuilds(t.Context(), other, b)
	}()

	// A's build is under way.
	require.Eventually(t, func() bool {
		var n int
		db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index WHERE relid = to_regclass('proxy_logs')`).Scan(&n)
		return n > 0
	}, 30*time.Second, 10*time.Millisecond)
	// A dies: its build is cancelled, its lease goes.
	killA()
	<-aDone
	a.Stop()
	var invalid []bool
	require.NoError(t, db.Raw(`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = ? AND n.nspname = current_schema()`,
		models.ProxyLogWindowIndex).Scan(&invalid).Error)
	// Normally an INVALID index; nothing at all if the build was cancelled
	// before it reached the catalog.
	require.NotEqual(t, []bool{true}, invalid, "the cancelled build left no usable index")

	select {
	case <-bDone:
	case <-time.After(2 * time.Minute):
		t.Fatal("the new leader did not build the index")
	}
	assert.True(t, windowIndexExists(t, db), "the new leader dropped the INVALID index and built it")
}
