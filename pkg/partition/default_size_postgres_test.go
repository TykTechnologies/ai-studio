package partition

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rows that waited in the DEFAULT partition move to the partition created for
// them, while others are being written: none is lost and none is refused.
func TestMaintainer_DrainsDefaultBeforeCreate_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.exec("ALTER TABLE calls DROP CONSTRAINT calls_pkey")
	f.exec("ALTER TABLE calls ALTER COLUMN time_stamp DROP NOT NULL")
	f.exec("CREATE TABLE calls_default PARTITION OF calls DEFAULT")
	f.exec("INSERT INTO calls (time_stamp, note) VALUES ('2027-01-09 08:00+00', 'late'), ('2027-01-10 08:00+00', 'today'), ('2020-01-01 08:00+00', 'old'), (NULL, 'no time')")
	f.register(Table{Ahead: 3})

	var written atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				// Across every period the pass creates.
				ts := at("2027-01-09T00:00:00Z").Add(time.Duration(i%120) * time.Hour)
				if assert.NoError(t, f.db.Exec("INSERT INTO calls (time_stamp, note) VALUES (?, 'writer')", ts).Error) {
					written.Add(1)
				}
			}
		})
	}
	require.Eventually(t, func() bool { return written.Load() > 200 }, 15*time.Second, 5*time.Millisecond)
	require.NoError(t, f.pass())
	after := written.Load()
	require.Eventually(t, func() bool { return written.Load() > after+200 }, 15*time.Second, 5*time.Millisecond)
	close(stop)
	wg.Wait()

	assert.Equal(t, []string{"calls_default", "calls_p20270109", "calls_p20270110", "calls_p20270111", "calls_p20270112", "calls_p20270113"}, f.partitions("calls"))
	assert.EqualValues(t, 4+written.Load(), f.count("calls"))
	assert.EqualValues(t, 2, f.count("calls_default"), "the old row and the one with no time stay")
	for table, note := range map[string]string{"calls_p20270109": "late", "calls_p20270110": "today"} {
		var n int64
		require.NoError(t, f.db.Table(table).Where("note = ?", note).Count(&n).Error)
		assert.EqualValues(t, 1, n, table)
	}
	assert.Empty(t, f.m.warned, "a DEFAULT partition is not reported")
}

// Columns are matched by name, as a DEFAULT partition can have them in
// another order than its parent.
func TestDrainsDefaultWithOtherColumnOrder_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.exec("CREATE TABLE calls_default (note text NOT NULL, time_stamp timestamptz NOT NULL, id bigint NOT NULL)")
	f.exec("ALTER TABLE calls ATTACH PARTITION calls_default DEFAULT")
	f.exec("INSERT INTO calls (id, time_stamp, note) VALUES (42, '2027-01-10 08:00+00', 'moved')")
	f.register(Table{Ahead: 1})
	require.NoError(t, f.pass())
	var row struct {
		ID   int64
		Note string
	}
	require.NoError(t, f.db.Table("calls_p20270110").Take(&row).Error)
	assert.EqualValues(t, 42, row.ID)
	assert.Equal(t, "moved", row.Note)
	assert.Zero(t, f.count("calls_default"))
}

// A reader of the DEFAULT partition that goes on to write is not picked as a
// deadlock victim: the maintainer gives up first and tries at the next pass.
func TestCreateGivesUpOnABusyDefault_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.exec("CREATE TABLE calls_default PARTITION OF calls DEFAULT")
	f.register(Table{Ahead: 5})
	tx := f.db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	var n int64
	require.NoError(t, tx.Table("calls").Count(&n).Error)

	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- f.pass() }()
	require.Eventually(t, func() bool {
		var waiting int64
		err := f.db.Raw("SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = 'calls_default'::regclass").Scan(&waiting).Error
		return err == nil && waiting > 0
	}, 5*time.Second, 5*time.Millisecond)
	require.NoError(t, tx.Exec("INSERT INTO calls (time_stamp) VALUES ('2027-01-10 08:00+00')").Error)
	err := <-done
	assert.ErrorContains(t, err, "lock timeout")
	assert.NotContains(t, err.Error(), "deadlock", "it gave up before Postgres had to pick a victim")
	assert.Less(t, time.Since(started), 2*lockTimeout, "one attempt, not one per partition")
	require.NoError(t, tx.Commit().Error)

	require.NoError(t, f.pass())
	assert.EqualValues(t, 1, f.count("calls_p20270110"))
}

// Creating partitions beside a DEFAULT one holds up the writers each time, so
// a pass stops when that has taken too long, and later passes go on.
func TestCreateBudgetWithDefault_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-10T12:00:00Z")
	f.m.createBudget = time.Nanosecond
	f.register(Table{Ahead: 1})
	f.createParent("events")
	f.register(Table{Name: "events", Ahead: 1})
	f.exec("CREATE TABLE calls_default PARTITION OF calls DEFAULT")
	for n := 2; n <= 4; n++ {
		require.NoError(t, f.pass())
		assert.Len(t, f.partitions("calls"), n, "one more a pass")
	}
	assert.Equal(t, []string{"calls_default", "calls_p20270109", "calls_p20270110", "calls_p20270111"}, f.partitions("calls"))
	assert.Len(t, f.partitions("events"), 3, "no limit without a DEFAULT partition")
}

// resize replaces the maintainer, as a restart with another
// ANALYTICS_PARTITION_SIZE does.
func (f *fixture) resize(g Granularity) {
	f.t.Helper()
	m, err := New(f.db, f.leader)
	require.NoError(f.t, err)
	m.now = f.m.now
	f.m = m
	f.register(Table{Granularity: g})
}

// The size of new partitions can change from month to day and back. Every
// hour from yesterday on is always in exactly one partition, and partitions
// of both sizes are dropped as soon as they expire.
func TestMaintainer_SizeChange_Postgres(t *testing.T) {
	f := newFixture(t, "2027-01-15T12:00:00Z")
	f.days = 40
	created := map[string]bool{}
	run := func(until string) {
		t.Helper()
		for ; f.clock.Before(at(until)); f.clock = f.clock.AddDate(0, 0, 1) {
			require.NoError(t, f.pass(), f.clock)
			have, err := f.m.inspect(t.Context(), Table{Name: "calls", Granularity: Day})
			require.NoError(t, err)
			require.NotEmpty(t, have.managed)
			for i, p := range have.managed {
				created[p.Name] = true
				assert.False(t, p.period.expired(f.clock, f.days), "%s: %s should have gone", f.clock, p.Name)
				if i > 0 {
					require.Equal(t, have.managed[i-1].period.to, p.period.from, "%s: a gap or overlap before %s", f.clock, p.Name)
				}
			}
			first, last := have.managed[0].period, have.managed[len(have.managed)-1].period
			assert.False(t, first.from.After(f.clock.AddDate(0, 0, -1)), "%s: yesterday", f.clock)
			assert.False(t, last.to.Before(f.clock.AddDate(0, 0, 7)), "%s: a week ahead", f.clock)
		}
	}

	f.resize(Month)
	run("2027-01-20T12:00:00Z")
	assert.Equal(t, []string{"calls_p202612", "calls_p202701", "calls_p202702", "calls_p202703"}, f.partitions("calls"))

	f.resize(Day)
	run("2027-04-26T12:00:00Z")
	assert.True(t, created["calls_p20270401"], "days from the first month without partitions")
	for name := range created {
		assert.NotRegexp(t, `^calls_p20270[123]\d\d$`, name, "months that had a partition keep it")
	}
	assert.False(t, f.exists("calls_p202702"), "the old size is dropped too")
	assert.True(t, f.exists("calls_p20270502"), "days reach into May")

	f.resize(Month)
	run("2027-08-01T12:00:00Z")
	assert.True(t, created["calls_p20270531"], "May had days, so it stays in days")
	assert.False(t, created["calls_p202705"])
	assert.True(t, created["calls_p202706"], "June had none")
	assert.False(t, f.exists("calls_p20270531"), "the days are dropped too")
	assert.Equal(t, []string{"calls_p202706", "calls_p202707", "calls_p202708", "calls_p202709"}, f.partitions("calls"))
}
