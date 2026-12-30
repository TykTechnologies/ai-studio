package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// sweepInterval is how often SQLite is looked at, as often as
	// pkg/partition looks at Postgres.
	sweepInterval = 10 * time.Minute
	// expiryGrace is how much longer than the retention a day is kept, as in
	// pkg/partition, for rows whose writer's clock is a little behind.
	expiryGrace = time.Hour
	// deleteBatch rows go at a time, with deletePause between batches, so
	// that SQLite's other writers get their turn.
	deleteBatch = 1000
	deletePause = 20 * time.Millisecond
	stopWait    = 10 * time.Second
)

// rawTables hold the raw ledger, blocks first: what is deleted of a day never
// leaves blocks without their call.
var rawTables = []string{"ledger_blocks", "ledger_calls"}

// beforeDayFunc is archiver.beforeDay, except in tests.
type beforeDayFunc func(ctx context.Context, db *gorm.DB, day time.Time) error

// StartRetention removes raw ledger rows past the retention, on the leading
// replica, until stop; on Postgres it also creates the partitions the rows go
// in. It does so while the ledger is off too: rows can then be stored as soon as
// it is switched on, and those from before it was switched off expire. In
// Community Edition it does nothing.
//
// With an archive set, a day is archived before it is removed. notify tells the
// administrators when that fails; nil tells nobody.
//
// stop has to be called before the lease is released.
func StartRetention(db *gorm.DB, leader partition.Leader, notify Notifier) (stop func(), err error) {
	if !config.IsEnterprise() {
		return func() {}, nil
	}
	a := &archiver{sink: archiveSink, notify: notify, now: time.Now, then: beforeDayGoes}
	if isSQLite(db) {
		return startSweeper(&sweeper{db: db, leader: leader, now: time.Now, beforeDay: a.beforeDay}), nil
	}
	m, err := newMaintainer(db, leader, a.beforeDay)
	if err != nil {
		return nil, err
	}
	m.Start()
	return m.Stop, nil
}

// StartIntegrityRetention removes the sessions of integrity alerts after days,
// the metadata retention of agent tracing, and the tool definitions and
// instruction files that nobody needs any more, on the leading replica, until
// stop.
// It does so with tracing and the ledger off too. In Community Edition it does
// nothing.
func StartIntegrityRetention(db *gorm.DB, leader partition.Leader, days int) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	db = dbhold.Unheld(db)
	return repeat(leader, "integrity alert session retention", sweepInterval, func(ctx context.Context) error {
		if !leader.IsLeader() {
			return nil
		}
		db, now := db.WithContext(ctx), time.Now()
		if _, err := models.PruneIntegritySessions(db, now.Add(-time.Duration(days)*24*time.Hour)); err != nil {
			return err
		}
		if _, err := models.PruneToolDefinitionPins(db, now); err != nil {
			return err
		}
		if _, err := models.PruneInstructionFiles(db, now); err != nil {
			return err
		}
		return models.PruneIntegrityAlertLimits(db, now)
	})
}

func newMaintainer(db *gorm.DB, leader partition.Leader, beforeDay beforeDayFunc) (*partition.Maintainer, error) {
	m, err := partition.New(db, leader)
	if err != nil {
		return nil, err
	}
	// As partition.New does: during an outage a pass fails and is tried again.
	db = dbhold.Unheld(db)
	for _, table := range rawTables {
		if err := m.Register(partition.Table{
			Name: table, Granularity: partition.Day,
			Retention: func(ctx context.Context) (int, error) { return retentionDays(ctx, db) },
			PreDrop: func(ctx context.Context, p partition.Partition) error {
				return beforeDay(ctx, db, p.From)
			},
		}); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func retentionDays(ctx context.Context, db *gorm.DB) (int, error) {
	s, err := Settings(db.WithContext(ctx))
	return s.RetentionDays, err
}

// sweeper deletes expired days on SQLite.
type sweeper struct {
	db        *gorm.DB
	leader    partition.Leader
	now       func() time.Time // time.Now, except in tests
	beforeDay beforeDayFunc
}

func startSweeper(s *sweeper) (stop func()) {
	return repeat(s.leader, "context ledger retention", sweepInterval, s.sweep)
}

// repeat runs fn now, every interval and when this replica starts to lead,
// until stop, which waits for it.
func repeat(leader partition.Leader, name string, interval time.Duration, fn func(context.Context) error) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	stopLeading := leader.OnLeading(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(done)
		safe.Loop(name, ctx.Done(), func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				if err := fn(ctx); err != nil && ctx.Err() == nil {
					logger.Errorf("%s failed, next attempt in %s at the latest: %v", name, interval, err)
				}
				select {
				case <-ctx.Done():
					return
				case <-wake:
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		stopLeading()
		cancel()
		waitFor(done, "the retention")
	}
}

// waitFor waits for a loop that was told to stop, as long as
// partition.Maintainer.Stop does.
func waitFor(done <-chan struct{}, what string) {
	select {
	case <-done:
	case <-time.After(stopWait):
		logger.Warnf("Context ledger: stopping %s timed out", what)
	}
}

// sweep deletes the expired days, oldest first.
func (s *sweeper) sweep(ctx context.Context) error {
	for ctx.Err() == nil && s.leader.IsLeader() {
		day, ok, err := s.oldestDay(ctx)
		if err != nil || !ok {
			return err
		}
		if gone, err := s.expired(ctx, day); err != nil || !gone {
			return err
		}
		if err := s.beforeDay(ctx, s.db, day); err != nil {
			return fmt.Errorf("day %s is kept: %w", day.Format(time.DateOnly), err)
		}
		// That can take long: the retention may have been raised meanwhile.
		if gone, err := s.expired(ctx, day); err != nil || !gone {
			return err
		}
		if done, err := s.deleteDay(ctx, day); err != nil || !done {
			return err
		}
	}
	return ctx.Err()
}

// oldestDay is the first UTC day with raw rows.
func (s *sweeper) oldestDay(ctx context.Context) (day time.Time, ok bool, err error) {
	for _, table := range rawTables {
		var at []time.Time
		if err := s.db.WithContext(ctx).Table(table).Order("called_at").Limit(1).Pluck("called_at", &at).Error; err != nil {
			return day, false, err
		}
		if len(at) == 0 {
			continue
		}
		if first := at[0].UTC().Truncate(24 * time.Hour); !ok || first.Before(day) {
			day, ok = first, true
		}
	}
	return day, ok, nil
}

func (s *sweeper) expired(ctx context.Context, day time.Time) (bool, error) {
	days, err := retentionDays(ctx, s.db)
	if err != nil {
		return false, err
	}
	return !day.AddDate(0, 0, 1).After(s.now().UTC().AddDate(0, 0, -days).Add(-expiryGrace)), nil
}

// deleteDay deletes the rows of day in batches. A row of an earlier day that came
// since the step before has its own turn. It reports false when it had to stop
// because this replica no longer leads.
func (s *sweeper) deleteDay(ctx context.Context, day time.Time) (done bool, err error) {
	var total int64
	for _, table := range rawTables {
		for {
			if !s.leader.IsLeader() {
				return false, ctx.Err()
			}
			res := s.db.WithContext(ctx).Exec("DELETE FROM "+table+" WHERE rowid IN (SELECT rowid FROM "+table+
				" WHERE called_at >= ? AND called_at < ? LIMIT ?)", day, day.AddDate(0, 0, 1), deleteBatch)
			if res.Error != nil {
				return false, res.Error
			}
			total += res.RowsAffected
			if res.RowsAffected < deleteBatch {
				break
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(deletePause):
			}
		}
	}
	logger.Infof("Context ledger: removed %d rows of %s, past the retention", total, day.Format(time.DateOnly))
	return true, nil
}
