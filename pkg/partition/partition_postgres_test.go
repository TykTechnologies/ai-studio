package partition

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// fakeLeader is a lease the test holds or not.
type fakeLeader struct {
	leads atomic.Bool
	mu    sync.Mutex
	fn    func() // nil when nothing is registered
}

func (l *fakeLeader) IsLeader() bool { return l.leads.Load() }

func (l *fakeLeader) OnLeading(fn func()) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fn = fn
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.fn = nil
	}
}

func (l *fakeLeader) gain() {
	l.leads.Store(true)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fn()
}

// leaseLeader is a replica's real lease as a Leader.
type leaseLeader struct{ *cluster.Leadership }

func (l leaseLeader) OnLeading(fn func()) func() {
	l.OnChange(func(leading bool) {
		if leading {
			fn()
		}
	})
	return func() {}
}

type fixture struct {
	t      *testing.T
	db     *gorm.DB
	m      *Maintainer
	leader *fakeLeader
	clock  time.Time
	// days is calls' retention.
	days int
}

// openSchema opens an empty schema of its own on DATABASE_URL, dropped
// afterwards. The maintainer needs none of Studio's tables but the lease's,
// so it is not migrated (pgtest.OpenPostgres migrates everything).
func openSchema(t *testing.T) *gorm.DB {
	t.Helper()
	base := pgtest.DSN(t)
	conf := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	admin, err := gorm.Open(postgres.Open(base), conf)
	require.NoError(t, err)
	schema := fmt.Sprintf("partition_test_%d", time.Now().UnixNano())
	require.NoError(t, admin.Exec(`CREATE SCHEMA "`+schema+`"`).Error)
	u, err := url.Parse(base)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := gorm.Open(postgres.Open(u.String()), conf)
	require.NoError(t, err)
	t.Cleanup(func() {
		if pool, err := db.DB(); err == nil {
			pool.Close()
		}
		admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
		if pool, err := admin.DB(); err == nil {
			pool.Close()
		}
	})
	return db
}

// newFixture is a leading Maintainer with a fake clock and a table "calls",
// partitioned by time_stamp, that is not registered yet.
func newFixture(t *testing.T, now string) *fixture {
	f := &fixture{t: t, db: openSchema(t), leader: &fakeLeader{}, clock: at(now)}
	f.leader.leads.Store(true)
	m, err := New(f.db, f.leader)
	require.NoError(t, err)
	m.now = func(context.Context) (time.Time, error) { return f.clock, nil }
	f.m = m
	f.createParent("calls")
	return f
}

func (f *fixture) exec(sql string) {
	f.t.Helper()
	require.NoError(f.t, f.db.Exec(sql).Error, sql)
}

func (f *fixture) createParent(name string) {
	f.t.Helper()
	f.exec(`CREATE TABLE ` + name + ` (id bigserial, time_stamp timestamptz NOT NULL, note text NOT NULL DEFAULT 'x', PRIMARY KEY (id, time_stamp)) PARTITION BY RANGE (time_stamp)`)
	f.exec(`CREATE INDEX ` + name + `_time ON ` + name + ` USING brin (time_stamp)`)
}

func (f *fixture) register(t Table) {
	f.t.Helper()
	if t.Name == "" {
		t.Name = "calls"
	}
	if t.Granularity == 0 {
		t.Granularity = Day
	}
	if t.Retention == nil {
		t.Retention = func(context.Context) (int, error) { return f.days, nil }
	}
	require.NoError(f.t, f.m.Register(t))
}

func (f *fixture) pass() error { return f.m.Pass(f.t.Context()) }

// partitions are the names of parent's partitions, in order.
func (f *fixture) partitions(parent string) []string {
	f.t.Helper()
	var names []string
	require.NoError(f.t, f.db.Raw(`SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = to_regclass(?) ORDER BY 1`, parent).Scan(&names).Error)
	return names
}

func (f *fixture) exists(table string) bool {
	f.t.Helper()
	var ok bool
	require.NoError(f.t, f.db.Raw("SELECT to_regclass(?) IS NOT NULL", table).Scan(&ok).Error)
	return ok
}

func (f *fixture) insert(ts string) error {
	return f.db.Exec("INSERT INTO calls (time_stamp) VALUES (?)", at(ts)).Error
}

func (f *fixture) count(table string) (n int64) {
	f.t.Helper()
	require.NoError(f.t, f.db.Table(table).Count(&n).Error)
	return n
}

// Partitions exist for yesterday, today and Ahead days, follow the clock,
// and take rows through the parent with its defaults and indexes.
func TestCreatesAhead_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-30T15:00:00Z")
	f.register(Table{Ahead: 2})
	require.NoError(t, f.pass())
	assert.Equal(t, []string{"calls_p20270129", "calls_p20270130", "calls_p20270131", "calls_p20270201"}, f.partitions("calls"))

	require.NoError(t, f.insert("2027-01-31T23:59:59Z"))
	require.NoError(t, f.insert("2027-02-01T00:00:00Z"))
	assert.EqualValues(t, 1, f.count("calls_p20270131"))
	assert.EqualValues(t, 1, f.count("calls_p20270201"))
	assert.Error(t, f.insert("2027-02-02T00:00:00Z"), "no partition yet")

	var indexes int64
	require.NoError(t, f.db.Raw(`SELECT count(*) FROM pg_inherits i JOIN pg_index x ON x.indexrelid = i.inhrelid
		WHERE x.indrelid = 'calls_p20270201'::regclass`).Scan(&indexes).Error)
	assert.EqualValues(t, 2, indexes, "the parent's indexes are attached")

	// Nothing to do; then a day later, one more.
	require.NoError(t, f.pass())
	f.clock = f.clock.AddDate(0, 0, 1)
	require.NoError(t, f.pass())
	assert.Len(t, f.partitions("calls"), 5)
	require.NoError(t, f.insert("2027-02-02T00:00:00Z"))
}

// A session TimeZone and DateStyle that print bounds differently change
// nothing, and an identity column works.
func TestSessionSettingsAndIdentity_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-30T15:00:00Z")
	sqlDB, err := f.db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	f.exec("SET TimeZone = 'Asia/Kolkata'")
	f.exec("SET DateStyle = 'German'")
	f.exec("CREATE TABLE events (id bigint GENERATED ALWAYS AS IDENTITY, time_stamp timestamptz NOT NULL) PARTITION BY RANGE (time_stamp)")
	f.days = 3
	f.register(Table{Name: "events", Ahead: 1})
	require.NoError(t, f.pass())
	require.NoError(t, f.pass())
	assert.Equal(t, []string{"events_p20270129", "events_p20270130", "events_p20270131"}, f.partitions("events"))
	f.exec("INSERT INTO events (time_stamp) VALUES ('2027-01-30 10:00+00'), ('2027-01-29 10:00+00')")
	f.clock = at("2027-02-02T01:00:00Z")
	require.NoError(t, f.pass())
	assert.NotContains(t, f.partitions("events"), "events_p20270129")
	assert.EqualValues(t, 1, f.count("events"))
}

func TestMonths_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-31T15:00:00Z")
	f.register(Table{Granularity: Month})
	require.NoError(t, f.pass())
	assert.Equal(t, []string{"calls_p202612", "calls_p202701", "calls_p202702", "calls_p202703"}, f.partitions("calls"))

	// Short retention: December goes, and is not created again.
	f.days = 1
	require.NoError(t, f.pass())
	assert.Equal(t, []string{"calls_p202701", "calls_p202702", "calls_p202703"}, f.partitions("calls"))
	require.NoError(t, f.pass())
	assert.NotContains(t, f.partitions("calls"), "calls_p202612")
}

// A partition goes once all of it is past the retention, not before, and
// its neighbours stay.
func TestDropsBeyondRetention_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	require.NoError(t, f.insert("2027-01-09T23:59:59Z"))
	require.NoError(t, f.insert("2027-01-10T00:00:00Z"))

	f.clock = at("2029-01-01T00:00:00Z")
	require.NoError(t, f.pass())
	assert.Contains(t, f.partitions("calls"), "calls_p20270109", "retention 0 keeps everything")

	f.days = 7
	f.clock = at("2027-01-17T00:59:59Z")
	require.NoError(t, f.pass())
	assert.EqualValues(t, 2, f.count("calls"), "still within the retention and its grace")

	f.clock = at("2027-01-17T01:00:00Z")
	require.NoError(t, f.pass())
	assert.False(t, f.exists("calls_p20270109"))
	assert.True(t, f.exists("calls_p20270110"))
	assert.EqualValues(t, 1, f.count("calls"))
}

// Everything that is not exactly a partition the maintainer gives this
// table survives, however old.
func TestDropsOnlyItsOwnPartitions_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.createParent("calls_extra")
	f.exec("CREATE SCHEMA other_part")
	t.Cleanup(func() { f.db.Exec("DROP SCHEMA other_part CASCADE") })
	day := func(name, parent, from, to, tail string) {
		f.exec("CREATE TABLE " + name + " PARTITION OF " + parent + " FOR VALUES FROM ('" + from + " 00:00+00') TO ('" + to + " 00:00+00')" + tail)
	}
	survivors := []string{
		"calls_by_hand",       // another name
		"calls_p20200201",     // the right name, two days wide
		"calls_p20200301",     // the right name, itself partitioned
		"calls_p20200401",     // detached
		"calls_p20200501",     // never attached
		"calls_default",       // default partition
		"calls_extra_p201001", // another table's
	}
	day("calls_by_hand", "calls", "2020-01-01", "2020-01-02", "")
	day("calls_p20200201", "calls", "2020-02-01", "2020-02-03", "")
	day("calls_p20200301", "calls", "2020-03-01", "2020-03-02", " PARTITION BY RANGE (time_stamp)")
	day("calls_p20200401", "calls", "2020-04-01", "2020-04-02", "")
	f.exec("ALTER TABLE calls DETACH PARTITION calls_p20200401")
	f.exec("CREATE TABLE calls_p20200501 (LIKE calls)")
	f.exec("CREATE TABLE calls_default PARTITION OF calls DEFAULT")
	day("calls_extra_p201001", "calls_extra", "2010-01-01", "2010-02-01", "")
	day("other_part.calls_p20200601", "calls", "2020-06-01", "2020-06-02", "")
	day("calls_p20200701", "calls", "2020-07-01", "2020-07-02", "") // its own

	f.days = 1
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	for _, name := range append(survivors, "other_part.calls_p20200601") {
		assert.True(t, f.exists(name), name)
	}
	assert.False(t, f.exists("calls_p20200701"))
}

// A failing (or panicking) hook keeps the partition and holds up nothing
// else; once it succeeds the partition goes. The hook still sees the rows.
func TestPreDropFailureBlocksTheDrop_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	var seen []Partition
	hook := func(p Partition) error { return nil }
	f.register(Table{Ahead: 1, PreDrop: func(_ context.Context, p Partition) error {
		seen = append(seen, p)
		return hook(p)
	}})
	require.NoError(t, f.pass())
	require.NoError(t, f.insert("2027-01-09T08:00:00Z"))
	assert.Empty(t, seen)

	f.days, f.clock = 7, at("2027-01-18T12:00:00Z") // the 9th and 10th expire
	hook = func(p Partition) error {
		if p.Name == "calls_p20270109" {
			return errors.New("bucket unreachable")
		}
		return nil
	}
	err := f.pass()
	assert.ErrorContains(t, err, "bucket unreachable")
	assert.True(t, f.exists("calls_p20270109"))
	assert.EqualValues(t, 1, f.count("calls"))
	assert.False(t, f.exists("calls_p20270110"), "the hook succeeded for this one")
	assert.True(t, f.exists("calls_p20270119"), "creation goes on")

	hook = func(Partition) error { panic("boom") }
	assert.ErrorContains(t, f.pass(), "panicked")
	assert.True(t, f.exists("calls_p20270109"))

	seen = nil
	var rows int64
	hook = func(p Partition) error { rows = f.count(p.Name); return nil }
	require.NoError(t, f.pass())
	assert.False(t, f.exists("calls_p20270109"))
	assert.EqualValues(t, 1, rows)
	require.Len(t, seen, 1)
	assert.Equal(t, "calls", seen[0].Table)
	assert.NotEmpty(t, seen[0].Schema)
	assert.True(t, seen[0].From.Equal(at("2027-01-09T00:00:00Z")) && seen[0].To.Equal(at("2027-01-10T00:00:00Z")))
}

// What changes while the hook runs counts: a raised retention, a lost
// lease, a retention that can no longer be read, a cancelled context.
func TestRecheckedAfterPreDrop_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	var during func()
	var retentionErr error
	f.register(Table{
		Ahead:     1,
		Retention: func(context.Context) (int, error) { return f.days, retentionErr },
		PreDrop:   func(context.Context, Partition) error { during(); return nil },
	})
	require.NoError(t, f.pass())
	f.clock = at("2027-01-17T12:00:00Z") // the 9th expires at 7 days
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	for name, change := range map[string]func(){
		"retention raised":     func() { f.days = 30 },
		"retention off":        func() { f.days = 0 },
		"lease lost":           func() { f.leader.leads.Store(false) },
		"retention unreadable": func() { retentionErr = errors.New("no settings") },
		"stopping":             cancel,
	} {
		f.days, retentionErr = 7, nil
		f.leader.leads.Store(true)
		ran := false
		during = func() { ran = true; change() }
		passCtx := t.Context()
		if name == "stopping" {
			passCtx = ctx
		}
		_ = f.m.Pass(passCtx)
		assert.True(t, ran, name)
		assert.True(t, f.exists("calls_p20270109"), name)
	}
}

// Without a usable retention nothing is dropped, and creation goes on.
func TestRetentionErrorDropsNothing_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	var retentionErr error
	f.register(Table{Ahead: 1, Retention: func(context.Context) (int, error) { return f.days, retentionErr }})
	require.NoError(t, f.pass())
	before := f.partitions("calls")

	f.clock = at("2028-01-10T12:00:00Z")
	f.days, retentionErr = 1, errors.New("no settings")
	assert.ErrorContains(t, f.pass(), "no settings")
	f.days, retentionErr = -5, nil
	assert.ErrorContains(t, f.pass(), "between 0 and")
	after := f.partitions("calls")
	assert.Subset(t, after, before)
	assert.Contains(t, after, "calls_p20280110")
}

// A table in use is not waited for long: the drop gives up, nothing is
// lost, and the next pass drops it.
func TestDropGivesUpOnALockedTable_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	require.NoError(t, f.insert("2027-01-09T08:00:00Z"))

	reader := f.db.Begin()
	require.NoError(t, reader.Error)
	var n int64
	require.NoError(t, reader.Table("calls").Count(&n).Error)
	f.days, f.clock = 7, at("2027-01-17T12:00:00Z")
	require.NoError(t, pgtest.Within(t, 30*time.Second, "pass", func() error {
		assert.ErrorContains(t, f.pass(), "lock timeout")
		return nil
	}))
	require.NoError(t, reader.Rollback().Error)
	assert.EqualValues(t, 1, f.count("calls"))
	assert.True(t, f.exists("calls_p20270117"), "a reader does not hold up creation")

	require.NoError(t, f.pass())
	assert.False(t, f.exists("calls_p20270109"))
}

// Something built on the partition keeps it: no CASCADE.
func TestDropRefusedByADependency_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	f.exec("CREATE VIEW ninth AS SELECT * FROM calls_p20270109")
	f.days, f.clock = 7, at("2027-01-17T12:00:00Z")
	assert.ErrorContains(t, f.pass(), "depend")
	assert.True(t, f.exists("calls_p20270109"))
}

// A partition replaced between inspection and drop is not dropped.
func TestDropChecksItIsTheSameTable_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	tbl := Table{Name: "calls", Granularity: Day, Ahead: 1, Retention: keep(7)}
	f.register(tbl)
	require.NoError(t, f.pass())
	have, err := f.m.inspect(t.Context(), tbl)
	require.NoError(t, err)
	old := have.managed[0]
	f.exec("DROP TABLE " + old.Name)
	require.NoError(t, f.pass())
	require.True(t, f.exists(old.Name))
	assert.ErrorContains(t, f.m.drop(t.Context(), tbl, have.schema, old), "changed")
	assert.True(t, f.exists(old.Name))
}

// A table that cannot be maintained is an error of its own and does not
// hold up the next one.
func TestUnusableTables_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.exec("CREATE TABLE plain (time_stamp timestamptz)")
	f.exec("CREATE TABLE local_time (time_stamp timestamp) PARTITION BY RANGE (time_stamp)")
	f.exec("CREATE TABLE listed (time_stamp timestamptz) PARTITION BY LIST (time_stamp)")
	f.exec("CREATE TABLE two_keys (a int, time_stamp timestamptz) PARTITION BY RANGE (time_stamp, a)")
	bad := []string{"missing", "plain", "local_time", "listed", "two_keys"}
	for _, name := range bad {
		f.register(Table{Name: name})
	}
	f.register(Table{Ahead: 1})
	err := f.pass()
	for _, name := range bad {
		assert.ErrorContains(t, err, "table "+name+": inspect")
	}
	assert.Len(t, f.partitions("calls"), 3)
}

// Two replicas on one database, each with its own claim on the real lease:
// only the leader creates and drops, and the other takes over after it.
func TestOnlyTheLeaderActs_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	require.NoError(t, f.db.AutoMigrate(&models.ClusterLease{}, &models.ClusterNode{}))
	type replica struct {
		m     *Maintainer
		lease *cluster.Leadership
		hooks atomic.Int64
	}
	newReplica := func(node string) *replica {
		r := &replica{lease: cluster.NewLeadership(f.db, cluster.LeaderLease, node,
			cluster.LeadershipOptions{TTL: time.Minute, Renew: 100 * time.Millisecond})}
		m, err := New(f.db, leaseLeader{r.lease})
		require.NoError(t, err)
		m.now = f.m.now
		require.NoError(t, m.Register(Table{Name: "calls", Granularity: Day, Ahead: 1,
			Retention: func(context.Context) (int, error) { return f.days, nil },
			PreDrop:   func(context.Context, Partition) error { r.hooks.Add(1); return nil }}))
		r.m = m
		r.lease.Start()
		t.Cleanup(r.lease.Stop)
		return r
	}
	a, b := newReplica("a"), newReplica("b")
	require.True(t, a.lease.IsLeader())
	require.False(t, b.lease.IsLeader())

	require.NoError(t, b.m.Pass(t.Context()))
	assert.Empty(t, f.partitions("calls"), "the follower creates nothing")
	require.NoError(t, a.m.Pass(t.Context()))
	assert.Len(t, f.partitions("calls"), 3)

	f.days, f.clock = 7, at("2027-01-17T12:00:00Z")
	require.NoError(t, b.m.Pass(t.Context()))
	assert.True(t, f.exists("calls_p20270109"), "the follower drops nothing")
	assert.Zero(t, b.hooks.Load())
	require.NoError(t, a.m.Pass(t.Context()))
	assert.False(t, f.exists("calls_p20270109"))
	assert.EqualValues(t, 1, a.hooks.Load())

	// Handover: b's loop hears that it gained the lease and catches up
	// without waiting for its next interval.
	f.clock = at("2027-01-18T12:00:00Z")
	b.m.Start()
	defer b.m.Stop()
	a.lease.Stop()
	require.Eventually(t, func() bool { return !f.exists("calls_p20270110") }, 15*time.Second, 50*time.Millisecond)
	assert.EqualValues(t, 1, b.hooks.Load())
	require.NoError(t, a.m.Pass(t.Context()))
	assert.EqualValues(t, 1, a.hooks.Load())
}

// The loop runs at Start and when the lease is gained; Stop cancels a hook
// in flight, whose partition stays.
func TestLoop_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.leader.leads.Store(false)
	started := make(chan struct{})
	f.register(Table{Ahead: 1, Retention: keep(7), PreDrop: func(ctx context.Context, _ Partition) error {
		close(started)
		<-ctx.Done()
		return nil // even a hook that ignores the cancellation
	}})
	f.exec("CREATE TABLE calls_p20260101 PARTITION OF calls FOR VALUES FROM ('2026-01-01 00:00+00') TO ('2026-01-02 00:00+00')")
	f.m.Start()
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, f.partitions("calls"), 1, "not leading")
	f.leader.gain()
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		t.Fatal("no pass after gaining the lease")
	}
	require.NoError(t, pgtest.Within(t, stopWait+5*time.Second, "Stop", func() error { f.m.Stop(); return nil }))
	select {
	case <-f.m.done:
	default:
		t.Error("Stop gave up waiting")
	}
	f.leader.mu.Lock()
	assert.Nil(t, f.leader.fn, "still registered with the lease")
	f.leader.mu.Unlock()
	assert.True(t, f.exists("calls_p20260101"))
	assert.Len(t, f.partitions("calls"), 4)
}

// The default clock is never ahead of the host's or the database's.
func TestEarlierClock_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	now, err := f.m.earlierClock(t.Context())
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), now, time.Minute)
	assert.False(t, now.After(time.Now()))
}

// expired adds partitions of parent for the first n days of 2020.
func (f *fixture) expired(parent string, n int) (names []string) {
	f.t.Helper()
	for d := 1; d <= n; d++ {
		name := fmt.Sprintf("%s_p202001%02d", parent, d)
		f.exec(fmt.Sprintf("CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('2020-01-%02d 00:00+00') TO ('2020-01-%02d 00:00+00')", name, parent, d, d+1))
		names = append(names, name)
	}
	return names
}

// insertStalls inserts into calls until the returned function is called,
// which says how long the inserts that had to wait took together. Call it
// before anything locks calls: it creates the partition for them.
func (f *fixture) insertStalls() func() time.Duration {
	f.exec("CREATE TABLE calls_p20270110 PARTITION OF calls FOR VALUES FROM ('2027-01-10 00:00+00') TO ('2027-01-11 00:00+00')")
	stop, total := make(chan struct{}), make(chan time.Duration, 1)
	go func() {
		var stalled time.Duration
		for {
			select {
			case <-stop:
				total <- stalled
				return
			default:
			}
			start := time.Now()
			assert.NoError(f.t, f.insert("2027-01-10T12:00:00Z"))
			if d := time.Since(start); d > lockTimeout/4 {
				stalled += d
			}
		}
	}()
	return func() time.Duration { close(stop); return <-total }
}

// A reader that blocks one drop blocks them all, so the pass tries only one:
// each attempt stalls the table's writers. Other tables go on.
func TestLockTimeoutEndsTheTablesDrops_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.createParent("events")
	names := f.expired("calls", 6)
	f.expired("events", 1)
	hooks := 0
	f.days = 7
	f.register(Table{Ahead: 1, PreDrop: func(context.Context, Partition) error { hooks++; return nil }})
	f.register(Table{Name: "events", Ahead: 1})

	stalled := f.insertStalls()
	reader := f.db.Begin()
	require.NoError(t, reader.Error)
	defer reader.Rollback()
	var n int64
	require.NoError(t, reader.Table("calls").Count(&n).Error)
	assert.ErrorContains(t, f.pass(), "lock timeout")
	// One lock timeout, with room for a slow machine; one per partition
	// would be six.
	assert.Less(t, stalled(), 3*lockTimeout)
	assert.Equal(t, 1, hooks, "drops attempted")
	assert.Subset(t, f.partitions("calls"), names)
	assert.False(t, f.exists("events_p20200101"))

	require.NoError(t, reader.Rollback().Error)
	require.NoError(t, f.pass())
	assert.NotContains(t, f.partitions("calls"), names[5])
	assert.Equal(t, 7, hooks)
}

// A partition someone reads directly is not waited for: the parent is locked
// by then, and its writers with it.
func TestDropDoesNotWaitForABusyPartition_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	names := f.expired("calls", 1)
	f.days = 7
	f.register(Table{Ahead: 1})
	stalled := f.insertStalls()
	reader := f.db.Begin()
	require.NoError(t, reader.Error)
	defer reader.Rollback()
	var n int64
	require.NoError(t, reader.Table(names[0]).Count(&n).Error)

	assert.ErrorContains(t, f.pass(), "could not obtain lock")
	assert.Less(t, stalled(), lockTimeout)
	assert.True(t, f.exists(names[0]))

	require.NoError(t, reader.Rollback().Error)
	require.NoError(t, f.pass())
	assert.False(t, f.exists(names[0]))
}

// A lease lost during one table's creates ends the pass for the others.
func TestLeaseLostBetweenTables_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.createParent("events")
	read := false
	f.register(Table{Ahead: 1, Retention: func(context.Context) (int, error) { f.leader.leads.Store(false); return 0, nil }})
	f.register(Table{Name: "events", Ahead: 1, Retention: func(context.Context) (int, error) { read = true; return 0, nil }})
	require.NoError(t, f.pass())
	assert.Empty(t, f.partitions("calls"))
	assert.Empty(t, f.partitions("events"))
	assert.False(t, read)
}

// While one table's hook hangs, every table already has its partitions.
func TestHangingHookDoesNotHoldUpCreation_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.createParent("events")
	f.expired("calls", 1)
	f.days = 7
	started, release := make(chan struct{}), make(chan struct{})
	f.register(Table{Ahead: 1, PreDrop: func(context.Context, Partition) error {
		close(started)
		<-release
		return nil
	}})
	f.register(Table{Name: "events", Ahead: 1})
	done := make(chan error, 1)
	go func() { done <- f.pass() }()
	<-started
	assert.Len(t, f.partitions("events"), 3)
	close(release)
	require.NoError(t, <-done)
}

// A hook past its deadline has failed even if it returns nil, and the
// table's other partitions wait for the next pass.
func TestPreDropDeadline_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	names := f.expired("calls", 2)
	f.days = 7
	f.m.hookTimeout = 100 * time.Millisecond
	hooks := 0
	f.register(Table{Ahead: 1, PreDrop: func(ctx context.Context, _ Partition) error {
		hooks++
		<-ctx.Done()
		return nil
	}})
	assert.ErrorIs(t, f.pass(), errHookTimeout)
	assert.Equal(t, 1, hooks)
	assert.Subset(t, f.partitions("calls"), names)
}

// The retention is read again right before a table's drops: hooks of the
// tables before it may have taken long.
func TestRetentionRaisedByAnEarlierTablesHook_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.createParent("events")
	f.expired("calls", 1)
	f.expired("events", 1)
	days := 7
	f.days = 7
	f.register(Table{Ahead: 1, PreDrop: func(context.Context, Partition) error { days = 0; return nil }})
	f.register(Table{Name: "events", Ahead: 1, Retention: func(context.Context) (int, error) { return days, nil }})
	require.NoError(t, f.pass())
	assert.False(t, f.exists("calls_p20200101"))
	assert.True(t, f.exists("events_p20200101"))
}

// untilGone leads until a table is gone.
type untilGone struct {
	fakeLeader
	f     *fixture
	table string
}

func (l *untilGone) IsLeader() bool { return l.f.exists(l.table) }

// A lease lost between two drops ends the pass, also without a hook.
func TestLeaseLostBetweenDrops_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	names := f.expired("calls", 3)
	f.days = 7
	f.m.leader = &untilGone{f: f, table: names[0]}
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	assert.False(t, f.exists(names[0]))
	assert.True(t, f.exists(names[1]))
	assert.True(t, f.exists(names[2]))
}

// A partition someone is detaching (DETACH CONCURRENTLY, interrupted) is
// theirs, not ours to drop.
func TestKeepsPartitionBeingDetached_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	var version int
	require.NoError(t, f.db.Raw("SELECT current_setting('server_version_num')::int").Scan(&version).Error)
	if version < 140000 {
		t.Skip("DETACH CONCURRENTLY needs Postgres 14")
	}
	names := f.expired("calls", 2)

	reader := f.db.Begin()
	require.NoError(t, reader.Error)
	defer reader.Rollback()
	var n int64
	require.NoError(t, reader.Table("calls").Count(&n).Error)
	pool, err := f.db.DB()
	require.NoError(t, err)
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(t.Context(), "SET statement_timeout = '1s'")
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), "ALTER TABLE calls DETACH PARTITION "+names[0]+" CONCURRENTLY")
	require.ErrorContains(t, err, "statement timeout")
	_, err = conn.ExecContext(t.Context(), "RESET statement_timeout")
	require.NoError(t, err)
	require.NoError(t, reader.Rollback().Error)
	var pending bool
	require.NoError(t, f.db.Raw("SELECT inhdetachpending FROM pg_inherits WHERE inhrelid = ?::regclass", names[0]).Scan(&pending).Error)
	require.True(t, pending)

	f.days = 7
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	assert.True(t, f.exists(names[0]))
	assert.False(t, f.exists(names[1]))
}

// During an outage the loop's statements fail at once; they do not wait it
// out in the write hold, past the lease's term.
func TestStatementsAreNotHeld_Postgres(t *testing.T) {
	db := openSchema(t)
	pool, err := db.DB()
	require.NoError(t, err)
	held := dbhold.New(pool, time.Minute, nil, 0)
	db.ConnPool, db.Statement.ConnPool = held, held
	m, err := New(db, &fakeLeader{})
	require.NoError(t, err)
	assert.NotSame(t, held, m.db.ConnPool)
	assert.NotSame(t, held, m.db.Statement.ConnPool)
	assert.Same(t, held, db.Statement.ConnPool, "the caller's own db stays held")
}
