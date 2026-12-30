package toolrules

import (
	"context"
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
	// sweepInterval is how often SQLite is looked at, and expiryGrace how much
	// longer than the retention a decision is kept: both as in pkg/partition.
	sweepInterval = 10 * time.Minute
	expiryGrace   = time.Hour
	// deleteBatch rows go at a time, with deletePause between batches, so
	// that SQLite's other writers get their turn.
	deleteBatch = 1000
	deletePause = 20 * time.Millisecond
	stopWait    = 10 * time.Second
)

// StartRetention removes the decisions past their retention, on the leading
// replica, until stop. On Postgres it also creates the partitions, without
// which no decision can be stored. In Community Edition it does nothing.
//
// stop has to be called before the lease is released.
func StartRetention(db *gorm.DB, leader partition.Leader) (stop func(), err error) {
	if !config.IsEnterprise() {
		return func() {}, nil
	}
	if db.Dialector.Name() != "postgres" {
		return startSweeper(db, leader), nil
	}
	m, err := newMaintainer(db, leader)
	if err != nil {
		return nil, err
	}
	m.Start()
	return m.Stop, nil
}

func newMaintainer(db *gorm.DB, leader partition.Leader) (*partition.Maintainer, error) {
	m, err := partition.New(db, leader)
	if err != nil {
		return nil, err
	}
	// As partition.New does: during an outage a pass fails and is tried again.
	db = dbhold.Unheld(db)
	return m, m.Register(partition.Table{
		Name: models.ToolDecision{}.TableName(), Granularity: partition.Day,
		Retention: func(ctx context.Context) (int, error) { return models.ToolDecisionRetentionDays(db.WithContext(ctx)) },
	})
}

func startSweeper(db *gorm.DB, leader partition.Leader) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		safe.Loop("tool decision retention", ctx.Done(), func() {
			ticker := time.NewTicker(sweepInterval)
			defer ticker.Stop()
			for {
				if leader.IsLeader() {
					if err := sweep(ctx, db, time.Now()); err != nil && ctx.Err() == nil {
						logger.Errorf("Tool decisions: removing expired ones failed, next attempt in %s: %v", sweepInterval, err)
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(stopWait):
			logger.Warnf("Tool decisions: stopping the retention timed out")
		}
	}
}

// sweep deletes the decisions that are expired at now.
func sweep(ctx context.Context, db *gorm.DB, now time.Time) error {
	db = db.WithContext(ctx)
	days, err := models.ToolDecisionRetentionDays(db)
	if err != nil {
		return err
	}
	before := now.UTC().AddDate(0, 0, -days).Add(-expiryGrace)
	for {
		res := db.Exec("DELETE FROM tool_decisions WHERE rowid IN (SELECT rowid FROM tool_decisions WHERE decided_at < ? LIMIT ?)", before, deleteBatch)
		if res.Error != nil || res.RowsAffected < deleteBatch {
			return res.Error
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(deletePause):
		}
	}
}
