package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// repositoriesEvery is how often repositories are looked through: all old ones,
// also those that stay for good, as a daily summary names them.
const repositoriesEvery = 24 * time.Hour

// StartRepositoryRetention removes the repositories that no call or session
// names any more, days after they were first seen, on the leading replica, until
// stop. days is the metadata retention of agent tracing. It does so in both
// editions, with tracing on or off. It keeps every repository for a day at least,
// as the call that names a new one is stored a little later. It also removes the
// reports of working copies that no longer count.
func StartRepositoryRetention(db *gorm.DB, leader partition.Leader, days int) (stop func()) {
	db, days = dbhold.Unheld(db), max(days, 1)
	var last time.Time
	return repeat(leader, "repository retention", sweepInterval, func(ctx context.Context) error {
		if !leader.IsLeader() {
			return nil
		}
		next := func() bool {
			select {
			case <-ctx.Done():
			case <-time.After(deletePause):
			}
			return ctx.Err() == nil && leader.IsLeader()
		}
		// Repositories are looked through also if this fails.
		reportsErr := pruneReports(db.WithContext(ctx), next)
		if time.Since(last) < repositoriesEvery {
			return reportsErr
		}
		// On Postgres, the first start of a version builds it in the background.
		if ready, err := models.ConcurrentIndexReady(ctx, db, models.ChatRecordVCSIndex); err != nil || !ready {
			return errors.Join(reportsErr, err)
		}
		_, err := models.PruneVCSRepositories(db.WithContext(ctx), time.Now().AddDate(0, 0, -days), next)
		if err == nil && leader.IsLeader() {
			last = time.Now()
		}
		return errors.Join(reportsErr, err)
	})
}

// pruneReports deletes the reports of working copies that no longer count, in
// batches, while next allows another.
func pruneReports(db *gorm.DB, next func() bool) error {
	now := time.Now()
	for {
		n, err := models.PruneVCSReports(db, now, deleteBatch)
		if err != nil || n == 0 || !next() {
			return err
		}
	}
}
