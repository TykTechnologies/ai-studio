package studio

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// indexBuildLeader is the leader lease index builds wait for
// (*cluster.Leadership).
type indexBuildLeader interface {
	IsLeader() bool
	OnChange(fn func(leading bool))
}

// runConcurrentIndexBuilds builds models.ConcurrentIndexes on Postgres
// once this replica leads, so replicas starting together do not build the
// same index at once, nor drop one another's build in progress (it looks
// INVALID until it finishes). A replica that never leads leaves them to the
// one that does; one that gains the lease later (the builder stopped) checks
// them then. It returns after one attempt, or when ctx ends: a failed build
// is tried again on the next start.
func runConcurrentIndexBuilds(ctx context.Context, db *gorm.DB, leader indexBuildLeader) {
	wake := make(chan struct{}, 1)
	// Registered before the first IsLeader, so no change falls between.
	leader.OnChange(func(leading bool) {
		if leading {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	})
	for !leader.IsLeader() {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
	if err := models.EnsureConcurrentIndexes(ctx, db); err != nil && ctx.Err() == nil {
		logger.Warnf("Building indexes on large tables: %v; queries that need them stay slow until they exist", err)
	}
}
