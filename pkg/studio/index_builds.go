package studio

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// indexBuildLeader is the leader lease index builds follow, in the shape of
// pkg/replicas (IsLeader, OnLeading). Studio passes studioLeader; tests
// pass a lease per replica, since pkg/replicas is process-wide.
type indexBuildLeader interface {
	IsLeader() bool
	OnLeading(fn func()) (remove func())
}

// studioLeader is this Studio's leader lease, with pkg/replicas.OnLeading
// (which the lease feeds) to hear it gained. IsLeader asks the lease rather
// than pkg/replicas, which answers true once Stop has disconnected the
// cluster: a replica that is stopping must not start a build.
type studioLeader struct{ lease *cluster.Leadership }

func (l studioLeader) IsLeader() bool                    { return l.lease.IsLeader() }
func (studioLeader) OnLeading(fn func()) (remove func()) { return replicas.OnLeading(fn) }

// indexBuildRetry is how long runConcurrentIndexBuilds waits before
// checking the indexes again while one is not built (variable for tests).
var indexBuildRetry = 5 * time.Minute

// runConcurrentIndexBuilds builds models.ConcurrentIndexes on Postgres
// while this replica leads, so replicas starting together do not build the
// same index at once, nor drop one another's build in progress (it looks
// INVALID until it finishes). Until every index is valid it tries again
// every indexBuildRetry, and at once when this replica gains the lease: a
// build that failed, or that was left to another session building on the
// table, is not abandoned until the next start. A replica that does not
// lead only checks whether the leader has built them. It returns once they
// are all valid, or when ctx ends.
func runConcurrentIndexBuilds(ctx context.Context, db *gorm.DB, leader indexBuildLeader) {
	wake := make(chan struct{}, 1)
	// Registered before the first IsLeader, so no change falls between.
	remove := leader.OnLeading(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	defer remove()
	for {
		if leader.IsLeader() {
			if err := models.EnsureConcurrentIndexes(ctx, db); err != nil && ctx.Err() == nil {
				logger.Warnf("Building indexes on large tables: %v; queries that need them stay slow until they exist (tried again in %s)", err, indexBuildRetry)
			}
		}
		if ctx.Err() != nil {
			return
		}
		ready, err := models.ConcurrentIndexesReady(ctx, db)
		if err != nil && ctx.Err() == nil {
			logger.Warnf("Checking indexes on large tables: %v", err)
		}
		if ready {
			return
		}
		retry := time.NewTimer(indexBuildRetry)
		select {
		case <-ctx.Done():
			retry.Stop()
			return
		case <-wake:
			retry.Stop()
		case <-retry.C:
		}
	}
}
