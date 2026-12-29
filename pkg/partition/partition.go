// Package partition maintains time-partitioned Postgres tables: it creates
// their partitions ahead of time and drops those past the table's retention.
//
// The owner of a table creates the parent (PARTITION BY RANGE on one
// timestamptz column) in its schema migration and registers it with a
// Maintainer. On the replica holding the leader lease the Maintainer then
// keeps the current period, the one before it and Table.Ahead periods after
// it covered, and drops partitions whose rows are all older than the
// retention, after the table's pre-drop hook has succeeded.
//
// What it drops is decided from the catalog, never from names alone: a
// partition must be attached to the registered parent (and not being
// detached), in the parent's schema, an ordinary table, and carry both the
// name and the exact bounds the Maintainer gives that period. Any other
// partition (one attached by hand) is left alone.
//
// A table's partition size can change: partitions of both sizes are
// maintained, and a calendar month (UTC) keeps the size it has. The new size
// applies from the first month that has no partition yet, so ranges never
// overlap.
//
// A table can have a DEFAULT partition for the rows no other one takes. It is
// never dropped. Its rows for a period move to that period's partition when
// that is created.
//
// Writers must not send rows older than the retention: once a partition is
// dropped Postgres refuses rows for its period, and a row written to an
// expired partition after the pre-drop hook has read it goes with it.
//
// Postgres only. On SQLite, delete old rows in batches instead.
package partition

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// interval is how often the leader looks at the registered tables. A
	// step that failed is tried again then.
	interval = 10 * time.Minute
	// stopWait bounds how long Stop waits for the pass in flight.
	stopWait = 10 * time.Second
	// preDropTimeout is the deadline of a pre-drop hook, and retentionTimeout
	// that of reading a retention: what they hold up is the next pass, which
	// creates partitions.
	preDropTimeout   = time.Hour
	retentionTimeout = 30 * time.Second
	// createBudget is how long a pass goes on creating partitions of a table
	// that has a DEFAULT one: each holds up the table's writers for a scan of
	// it, and a size change can need dozens. The rest wait for the next pass.
	createBudget = 2 * time.Second

	defaultAheadDays   = 7
	defaultAheadMonths = 2
	// maxAhead and maxRetentionDays reject values that can only be mistakes.
	maxAhead         = 366
	maxRetentionDays = 36500
)

// ErrPostgresOnly is returned by New for any other database.
var ErrPostgresOnly = errors.New("partition: table partitions need PostgreSQL")

// Table is a time-partitioned table to maintain.
type Table struct {
	// Name is the parent table, in the connection's current schema.
	Name string
	// Granularity is the size of new partitions (see the package comment for
	// changing it).
	Granularity Granularity
	// Ahead is how many periods after the current one have a partition; 0
	// is the default, 7 days or 2 months.
	Ahead int
	// Retention returns how many days rows are kept; 0 keeps everything.
	// It is read at every pass, and again after PreDrop, so a changed
	// setting applies without a restart. An error drops nothing. It must
	// return when ctx is done, which is after 30 seconds at the latest.
	Retention func(ctx context.Context) (days int, err error)
	// PreDrop, if set, runs before a partition is dropped, while it is
	// still attached and readable. An error (or a panic) keeps the
	// partition; the next pass tries again.
	//
	// It must return when ctx is done: no pass creates partitions while it
	// runs. ctx has a deadline of one hour; past it the run counts as failed,
	// whatever the hook returns, so work that takes longer has to carry on
	// from where the last run stopped.
	//
	// It must handle all of p, from From to To: whatever the current
	// Granularity, p can be a day or a month.
	//
	// It must be idempotent and safe to run twice at once: it may run again
	// for the same partition, and losing the lease does not cancel it, so
	// the new leader can start its own run beside it.
	PreDrop func(ctx context.Context, p Partition) error
}

// Partition is one partition of a registered table, holding the rows from
// From up to but not including To.
type Partition struct {
	Table    string
	Schema   string
	Name     string
	From, To time.Time
}

// tableName is what Register accepts: plain lower-case identifiers, short
// enough for a partition suffix (_p20260131) within Postgres' 63 bytes.
var tableName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,52}$`)

func (t Table) validate() error {
	switch {
	case !tableName.MatchString(t.Name):
		return fmt.Errorf("partition: invalid table name %q", t.Name)
	case t.Granularity != Day && t.Granularity != Month:
		return fmt.Errorf("partition: table %s: unknown granularity %d", t.Name, t.Granularity)
	case t.Ahead < 0 || t.Ahead > maxAhead:
		return fmt.Errorf("partition: table %s: ahead must be between 0 and %d, not %d", t.Name, maxAhead, t.Ahead)
	case t.Retention == nil:
		return fmt.Errorf("partition: table %s: no retention", t.Name)
	}
	return nil
}

// retention reads and checks the table's retention.
func (t Table) retention(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, retentionTimeout)
	defer cancel()
	days, err := t.Retention(ctx)
	if err != nil {
		return 0, fmt.Errorf("read retention: %w", err)
	}
	if days < 0 || days > maxRetentionDays {
		return 0, fmt.Errorf("retention must be between 0 and %d days, not %d", maxRetentionDays, days)
	}
	return days, nil
}

// Leader is the leader lease the Maintainer works under. IsLeader must
// answer false once the replica is stopping, so adapt the lease itself
// (pkg/cluster.Leadership, as pkg/studio's studioLeader does) rather than
// use pkg/replicas.IsLeader, which answers true when no cluster is connected.
type Leader interface {
	IsLeader() bool
	// OnLeading registers fn to run when this replica gains the lease.
	OnLeading(fn func()) (remove func())
}

// Maintainer maintains the registered tables while this replica leads.
type Maintainer struct {
	db     *gorm.DB
	leader Leader
	// now is the time partitions are created and dropped by.
	now func(ctx context.Context) (time.Time, error)
	// hookTimeout is preDropTimeout, except in tests.
	hookTimeout time.Duration
	// createBudget is the constant, except in tests.
	createBudget time.Duration

	mu     sync.Mutex
	tables []Table

	// passMu serializes passes; warned holds the partitions already
	// reported as not managed (under passMu).
	passMu sync.Mutex
	warned map[string]bool

	// lifeMu guards the fields below; Start sets the last three.
	lifeMu      sync.Mutex
	stopped     bool
	stopLeading func()
	cancel      context.CancelFunc
	done        chan struct{}
}

// New returns a Maintainer on db. It does nothing until Start.
func New(db *gorm.DB, leader Leader) (*Maintainer, error) {
	if db == nil || leader == nil {
		return nil, errors.New("partition: a database and a leader are required")
	}
	if db.Dialector.Name() != "postgres" {
		return nil, ErrPostgresOnly
	}
	// Unheld: during an outage a pass fails and is tried again; waiting it
	// out could outlast the lease.
	m := &Maintainer{db: dbhold.Unheld(db), leader: leader, hookTimeout: preDropTimeout, createBudget: createBudget, warned: map[string]bool{}}
	m.now = m.earlierClock
	return m, nil
}

// Register adds a table; it is maintained from the next pass on.
func (m *Maintainer) Register(t Table) error {
	if err := t.validate(); err != nil {
		return err
	}
	if t.Ahead == 0 {
		t.Ahead = defaultAheadDays
		if t.Granularity == Month {
			t.Ahead = defaultAheadMonths
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, have := range m.tables {
		if have.Name == t.Name {
			return fmt.Errorf("partition: table %s is already registered", t.Name)
		}
	}
	m.tables = append(m.tables, t)
	return nil
}

// Start runs a pass now, every interval, and whenever this replica gains
// the lease, in the background until Stop. It does nothing the second time,
// or after Stop.
func (m *Maintainer) Start() {
	m.lifeMu.Lock()
	defer m.lifeMu.Unlock()
	if m.cancel != nil || m.stopped {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.cancel, m.done = cancel, done
	wake := make(chan struct{}, 1)
	// Registered before the first pass, so no change falls between.
	m.stopLeading = m.leader.OnLeading(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(done)
		safe.Loop("partition maintainer", ctx.Done(), func() { m.loop(ctx, wake) })
	}()
}

func (m *Maintainer) loop(ctx context.Context, wake <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := m.Pass(ctx); err != nil && ctx.Err() == nil {
			logger.Errorf("Partition maintenance failed, next attempt in %s at the latest: %v", interval, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

// Stop ends the loop, cancelling the pass in flight and waiting for it. Call
// it before the lease is released. A hook that ignores its context goes on
// after Stop has returned, but its partition is not dropped.
func (m *Maintainer) Stop() {
	m.lifeMu.Lock()
	m.stopped = true
	cancel, done, stopLeading := m.cancel, m.done, m.stopLeading
	m.lifeMu.Unlock()
	if cancel == nil {
		return
	}
	stopLeading()
	cancel()
	select {
	case <-done:
	case <-time.After(stopWait):
		logger.Warn("Partition maintenance did not stop in time")
	}
}

// Pass maintains every registered table once, if this replica leads. A
// table that fails does not hold up the others; the errors are joined.
func (m *Maintainer) Pass(ctx context.Context) error {
	m.passMu.Lock()
	defer m.passMu.Unlock()
	m.mu.Lock()
	tables := append([]Table(nil), m.tables...)
	m.mu.Unlock()
	if len(tables) == 0 || !m.leader.IsLeader() {
		return nil
	}
	now, err := m.now(ctx)
	if err != nil {
		return fmt.Errorf("partition: read the database's clock: %w", err)
	}
	var errs []error
	fail := func(t Table, step string, err error) {
		if ctx.Err() == nil { // not what Stop interrupted
			metrics.RecordPartitionFailure(ctx, t.Name, step)
		}
		errs = append(errs, fmt.Errorf("table %s: %s: %w", t.Name, step, err))
	}
	// Every table gets its partitions before any hook or drop, which can
	// take long: without a partition, inserts fail.
	var healthy []Table
	for _, t := range tables {
		if m.createMissing(ctx, t, now, fail) {
			healthy = append(healthy, t)
		}
	}
	for _, t := range healthy {
		m.dropExpired(ctx, t, now, fail)
	}
	return errors.Join(errs...)
}

// failFunc reports a failed step on a table.
type failFunc func(t Table, step string, err error)

// active reports whether the pass may go on.
func (m *Maintainer) active(ctx context.Context) bool {
	return ctx.Err() == nil && m.leader.IsLeader()
}

// createMissing creates t's missing partitions. It returns false if the
// table or its retention could not be read, so nothing of it may be dropped.
func (m *Maintainer) createMissing(ctx context.Context, t Table, now time.Time, fail failFunc) (ok bool) {
	if !m.active(ctx) {
		return false
	}
	have, err := m.inspect(ctx, t)
	if err != nil {
		fail(t, "inspect", err)
		return false
	}
	days, err := t.retention(ctx)
	if ok = err == nil; !ok {
		// Nothing is dropped, but new rows still need partitions.
		fail(t, "retention", err)
	}
	var spent time.Duration
	for _, w := range t.wanted(have, now, days, ok) {
		if have.covers(w.period) {
			continue
		}
		if !m.active(ctx) {
			return false
		}
		if have.fallback != "" && spent >= m.createBudget {
			logger.Infof("Table %s needs more partitions; they are created at the next pass, as its DEFAULT partition %s makes creating them slow", t.Name, have.fallback)
			break
		}
		started := time.Now()
		moved, err := m.create(ctx, t, have, w)
		spent += time.Since(started)
		if err != nil {
			fail(t, "create", err)
			if have.fallback != "" && isLockTimeout(err) {
				// Writers queued behind the attempt, and their rows have the
				// DEFAULT partition: the rest can wait for the next pass.
				break
			}
			continue
		}
		metrics.RecordPartitionCreated(ctx, t.Name)
		logger.Infof("Created partition %s", w.size.partitionName(t.Name, w.period))
		if moved > 0 {
			logger.Infof("Moved %d rows to it from the DEFAULT partition %s", moved, have.fallback)
		}
	}
	return ok
}

// dropExpired drops t's expired partitions. It reads the table and its
// retention anew, as other tables' hooks may have run since createMissing.
func (m *Maintainer) dropExpired(ctx context.Context, t Table, now time.Time, fail failFunc) {
	if !m.active(ctx) {
		return
	}
	have, err := m.inspect(ctx, t)
	if err != nil {
		fail(t, "inspect", err)
		return
	}
	days, err := t.retention(ctx)
	if err != nil {
		fail(t, "retention", err)
		return
	}
	for _, part := range have.managed {
		if !part.period.expired(now, days) {
			continue
		}
		if !m.active(ctx) {
			return
		}
		if t.PreDrop != nil {
			if err := m.runPreDrop(ctx, t, have.schema, part); err != nil {
				fail(t, "pre_drop", fmt.Errorf("partition %s is kept: %w", part.Name, err))
				if errors.Is(err, errHookTimeout) {
					return // the next one would likely hang as well
				}
				continue
			}
			// The hook can take long: the retention may have been raised
			// and the lease lost meanwhile.
			if days, err = t.retention(ctx); err != nil {
				fail(t, "retention", err)
				return
			}
			if !part.period.expired(now, days) {
				continue
			}
			if !m.active(ctx) {
				return
			}
		}
		if err := m.drop(ctx, t, have.schema, part); err != nil {
			fail(t, "drop", fmt.Errorf("partition %s: %w", part.Name, err))
			if isLockTimeout(err) {
				// Reads and writes of the table queued behind the attempt;
				// another one now would stall them again.
				return
			}
			continue
		}
		metrics.RecordPartitionDropped(ctx, t.Name)
		logger.Infof("Dropped partition %s: its rows are older than the retention of %d days", part.Name, days)
	}
}

// sizedPeriod is a period and the size of partition it is for.
type sizedPeriod struct {
	size   Granularity
	period period
}

// periodAt is the period that needs a partition at at: of the size that at's
// calendar month has partitions of already, or else of t's.
func (t Table) periodAt(have layout, at time.Time) sizedPeriod {
	size := t.Granularity
	month := Month.periodAt(at)
	for _, m := range have.managed {
		if m.period.from.Before(month.to) && month.from.Before(m.period.to) {
			size = m.size
			break
		}
	}
	return sizedPeriod{size, size.periodAt(at)}
}

// wanted are the periods that need a partition at now: the previous one
// (rows still arriving from edges), the current one and those up to the end of
// the t.Ahead-th period of t's size after it. The previous one is left out
// when it is past the retention, or the retention is not known.
func (t Table) wanted(have layout, now time.Time, days int, daysKnown bool) []sizedPeriod {
	end := t.Granularity.periodAt(now)
	for range t.Ahead {
		end = t.Granularity.next(end)
	}
	var out []sizedPeriod
	p := t.periodAt(have, now)
	if prev := t.periodAt(have, p.period.from.Add(-time.Nanosecond)); daysKnown && !prev.period.expired(now, days) {
		out = append(out, prev)
	}
	for ; p.period.from.Before(end.to); p = t.periodAt(have, p.period.to) {
		out = append(out, p)
	}
	return out
}

var errHookTimeout = errors.New("the pre-drop hook ran past its deadline")

// runPreDrop runs the hook; a panic counts as a failure, and so does running
// past the deadline, as the hook may have stopped early without saying so.
func (m *Maintainer) runPreDrop(ctx context.Context, t Table, schema string, part managedPartition) error {
	hookCtx, cancel := context.WithTimeout(ctx, m.hookTimeout)
	defer cancel()
	err := errors.New("the pre-drop hook panicked")
	safe.CallRedacted("partition pre-drop hook for "+t.Name, func() {
		err = t.PreDrop(hookCtx, Partition{
			Table: t.Name, Schema: schema, Name: part.Name,
			From: part.period.from, To: part.period.to,
		})
	})
	if errors.Is(hookCtx.Err(), context.DeadlineExceeded) {
		return errors.Join(errHookTimeout, err)
	}
	return err
}
