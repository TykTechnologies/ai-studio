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

// indexBuildRetry is how long runConcurrentIndexBuilds waits before it
// checks the indexes again while one is not built, and its first wait after
// a failed build (variable for tests). Each further failure doubles the
// wait, up to indexBuildRetryMax: a build that fails for a lasting reason
// (disk full, permissions) must not rescan a table of hundreds of GB every
// few minutes.
var indexBuildRetry = 5 * time.Minute

const indexBuildRetryMax = 6 * time.Hour

// indexBuildClock is the time source of the retries (a fake in tests).
type indexBuildClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// runConcurrentIndexBuilds builds models.ConcurrentIndexes on Postgres
// while this replica leads, so replicas starting together do not build the
// same index at once, nor drop one another's build in progress (it looks
// INVALID until it finishes). Until every index is valid it checks again:
// after indexBuildRetry while the build is left to another session
// building on the table, after a wait that doubles with each failed build
// (up to indexBuildRetryMax), and at once when this replica gains the
// lease, which also starts the doubling over. A replica that does not lead
// only checks, every indexBuildRetry, whether the leader has built them. It
// returns once they are all valid, or when ctx ends.
func runConcurrentIndexBuilds(ctx context.Context, db *gorm.DB, leader indexBuildLeader) {
	runConcurrentIndexBuildsWith(ctx, db, leader, realClock{})
}

func runConcurrentIndexBuildsWith(ctx context.Context, db *gorm.DB, leader indexBuildLeader, clock indexBuildClock) {
	wake := make(chan struct{}, 1)
	// Registered before the first IsLeader, so no change falls between.
	remove := leader.OnLeading(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	defer remove()
	backoff := indexBuildRetry
	for {
		wait := indexBuildRetry
		if leader.IsLeader() {
			err := models.EnsureConcurrentIndexes(ctx, db)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				wait = backoff
				backoff = min(backoff*2, indexBuildRetryMax)
				logger.Warnf("Building indexes on large tables failed: %v; queries that need them stay slow until they exist. Next attempt at %s (in %s)",
					err, clock.Now().Add(wait).UTC().Format(time.RFC3339), wait)
			}
		}
		ready, err := models.ConcurrentIndexesReady(ctx, db)
		if err != nil && ctx.Err() == nil {
			logger.Warnf("Checking indexes on large tables: %v", err)
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
			backoff = indexBuildRetry
		case <-clock.After(wait):
		}
	}
}
