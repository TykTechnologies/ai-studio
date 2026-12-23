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
	listeners map[int]func()
	next      int
}

func (f *fakeLeader) IsLeader() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leading
}

func (f *fakeLeader) OnLeading(fn func()) (remove func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listeners == nil {
		f.listeners = map[int]func(){}
	}
	id := f.next
	f.next++
	f.listeners[id] = fn
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.listeners, id)
	}
}

func (f *fakeLeader) listening() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.listeners)
}

func (f *fakeLeader) set(leading bool) {
	f.mu.Lock()
	f.leading = leading
	var fns []func()
	for _, fn := range f.listeners {
		fns = append(fns, fn)
	}
	f.mu.Unlock()
	if leading {
		for _, fn := range fns {
			fn()
		}
	}
}

// leaseLeader is a replica's own lease (studioLeader takes OnLeading from
// pkg/replicas, which is process-wide).
type leaseLeader struct{ *cluster.Leadership }

func (l leaseLeader) OnLeading(fn func()) (remove func()) {
	l.OnChange(func(leading bool) {
		if leading {
			fn()
		}
	})
	return func() {}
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
	assert.Zero(t, leader.listening(), "the lease listener is removed")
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

// holdIndexBuild opens a transaction that has written to proxy_logs: a
// concurrent index build waits for it until release commits it, so the
// build stays in progress for as long as the test needs.
func holdIndexBuild(t *testing.T, db *gorm.DB) (release func()) {
	t.Helper()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, tx.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 200)`).Error)
	var once sync.Once
	release = func() { once.Do(func() { require.NoError(t, tx.Commit().Error) }) }
	t.Cleanup(release)
	return release
}

// indexBuilders lists the sessions running a CREATE INDEX on proxy_logs.
func indexBuilders(t *testing.T, db *gorm.DB) []int {
	t.Helper()
	var pids []int
	require.NoError(t, db.Raw(`SELECT pid FROM pg_stat_progress_create_index WHERE relid = to_regclass('proxy_logs')`).Scan(&pids).Error)
	return pids
}

// waitIndexBuildHeld waits until a build waits for the writer that
// holdIndexBuild keeps open. The INVALID index is in the catalog by then.
// Postgres lists the build from before that, so its being listed is not
// enough.
func waitIndexBuildHeld(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n int
		db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index
			WHERE relid = to_regclass('proxy_logs') AND phase = 'waiting for writers before build'`).Scan(&n)
		return n > 0
	}, 30*time.Second, 10*time.Millisecond, "the build waits for the open writer")
}

// Two replicas starting together on Postgres: the one holding the leader
// lease builds the index; the other neither builds it nor drops the build
// in progress.
func TestConcurrentIndexBuilds_TwoReplicasStartingTogether(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	pools := []*gorm.DB{db, replicaPool(t, db)}
	release := holdIndexBuild(t, db)

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	var leases []*cluster.Leadership
	for i, pool := range pools {
		l := cluster.NewLeadership(pool, cluster.LeaderLease, []string{"a", "b"}[i], cluster.LeadershipOptions{})
		leases = append(leases, l)
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Start()
			runConcurrentIndexBuilds(ctx, pool, leaseLeader{l})
		}()
		t.Cleanup(l.Stop)
	}

	// The leader's build waits for the open writer; meanwhile nobody else
	// builds, and the build is not dropped.
	waitIndexBuildHeld(t, db)
	first := indexBuilders(t, db)
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, first, indexBuilders(t, db), "one build, still the same one")
	assert.Len(t, first, 1)
	leaders := 0
	for _, l := range leases {
		if l.IsLeader() {
			leaders++
		}
	}
	assert.Equal(t, 1, leaders)

	release()
	require.Eventually(t, func() bool { return windowIndexExists(t, db) }, 30*time.Second, 20*time.Millisecond)
	// The replica that does not lead is still waiting for the lease;
	// stopping ends its wait.
	cancel()
	wg.Wait()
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
		runConcurrentIndexBuilds(t.Context(), db, leaseLeader{l})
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
	other := replicaPool(t, db)
	release := holdIndexBuild(t, db)
	opts := cluster.LeadershipOptions{TTL: 3 * time.Second, Renew: 200 * time.Millisecond}

	a := cluster.NewLeadership(db, cluster.LeaderLease, "a", opts)
	a.Start()
	require.True(t, a.IsLeader())
	aCtx, killA := context.WithCancel(t.Context())
	aDone := make(chan struct{})
	go func() {
		defer close(aDone)
		runConcurrentIndexBuilds(aCtx, db, leaseLeader{a})
	}()
	b := cluster.NewLeadership(other, cluster.LeaderLease, "b", opts)
	b.Start()
	t.Cleanup(b.Stop)
	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		runConcurrentIndexBuilds(t.Context(), other, leaseLeader{b})
	}()

	// A's build is under way (waiting for the open writer).
	waitIndexBuildHeld(t, db)
	// A dies: its build is cancelled, its lease goes.
	killA()
	<-aDone
	a.Stop()
	var invalid []bool
	require.NoError(t, db.Raw(`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = ? AND n.nspname = current_schema()`,
		models.ProxyLogWindowIndex).Scan(&invalid).Error)
	require.Equal(t, []bool{false}, invalid, "the cancelled build left an INVALID index")
	release()

	select {
	case <-bDone:
	case <-time.After(2 * time.Minute):
		t.Fatal("the new leader did not build the index")
	}
	assert.True(t, windowIndexExists(t, db), "the new leader dropped the INVALID index and built it")
}

// The leader finds another session building an index on the table (an
// administrator by hand), so it leaves the index alone; that build is
// cancelled and leaves it INVALID. The leader does not wait for its next
// start: its next attempt drops the leftover and builds the index.
func TestConcurrentIndexBuilds_RetriesWhileNotBuilt(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	retry := indexBuildRetry
	indexBuildRetry = 200 * time.Millisecond
	t.Cleanup(func() { indexBuildRetry = retry })

	admin := replicaPool(t, db)
	release := holdIndexBuild(t, db)
	adminCtx, cancelAdmin := context.WithCancel(t.Context())
	adminDone := make(chan error, 1)
	go func() {
		adminDone <- admin.WithContext(adminCtx).Exec("CREATE INDEX CONCURRENTLY " + models.ProxyLogWindowIndex +
			" ON proxy_logs (time_stamp, response_code) WHERE deleted_at IS NULL").Error
	}()
	// The hand build is in the catalog (INVALID) and in progress.
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, db.Raw(`SELECT COUNT(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relname = ? AND n.nspname = current_schema()`, models.ProxyLogWindowIndex).Scan(&n).Error)
		return n == 1 && len(indexBuilders(t, db)) > 0
	}, 30*time.Second, 10*time.Millisecond)

	leader := &fakeLeader{leading: true}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConcurrentIndexBuilds(t.Context(), db, leader)
	}()
	// A few attempts pass; each leaves the hand build alone.
	time.Sleep(3 * indexBuildRetry)
	assert.Len(t, indexBuilders(t, db), 1, "only the hand build")
	select {
	case <-done:
		t.Fatal("returned while the index was not built")
	default:
	}

	cancelAdmin()
	require.Error(t, <-adminDone)
	release()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the leader did not build the index after the hand build failed")
	}
	assert.True(t, windowIndexExists(t, db), "the leader dropped the INVALID leftover and built the index")
}

// fakeClock hands each wait the runner asks for to the test, which ends it.
type fakeClock struct {
	waits chan time.Duration
	fire  chan time.Time
	stop  chan struct{}
}

func (c *fakeClock) Now() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	select {
	case c.waits <- d:
	case <-c.stop:
	}
	return c.fire
}

// A build that keeps failing is retried after 5 minutes, then twice as
// long each time up to 6 hours; gaining the lease retries at once and
// starts the doubling over.
func TestConcurrentIndexBuilds_BackoffSchedule(t *testing.T) {
	// No proxy_logs table: every build fails.
	db := pgtest.OpenSQLite(t)
	clock := &fakeClock{waits: make(chan time.Duration), fire: make(chan time.Time), stop: make(chan struct{})}
	leader := &fakeLeader{leading: true}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConcurrentIndexBuildsWith(ctx, db, leader, clock)
	}()
	t.Cleanup(func() { cancel(); close(clock.stop); <-done })

	next := func() time.Duration {
		t.Helper()
		select {
		case d := <-clock.waits:
			return d
		case <-time.After(10 * time.Second):
			t.Fatal("the runner did not wait for a retry")
			return 0
		}
	}
	var got []time.Duration
	for range 9 {
		got = append(got, next())
		clock.fire <- time.Time{}
	}
	m := time.Minute
	assert.Equal(t, []time.Duration{5 * m, 10 * m, 20 * m, 40 * m, 80 * m, 160 * m, 320 * m, 360 * m, 360 * m}, got)

	// Gaining the lease (after losing it) retries at once, from 5 minutes.
	got = got[:0]
	got = append(got, next())
	leader.set(true) // ends the pending wait without firing it
	for range 2 {
		got = append(got, next())
		clock.fire <- time.Time{}
	}
	assert.Equal(t, []time.Duration{360 * m, 5 * m, 10 * m}, got)
}
