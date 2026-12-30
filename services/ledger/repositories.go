package ledger

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// StartRepositoryRetention removes the repositories that no call or session
// names any more, days after they were first seen, on the leading replica, until
// stop. days is the metadata retention of agent tracing. It does so in both
// editions, with tracing on or off.
func StartRepositoryRetention(db *gorm.DB, leader partition.Leader, days int) (stop func()) {
	db = dbhold.Unheld(db)
	return repeat(leader, "repository retention", sweepInterval, func(ctx context.Context) error {
		if !leader.IsLeader() {
			return nil
		}
		_, err := models.PruneVCSRepositories(db.WithContext(ctx), time.Now().AddDate(0, 0, -days))
		return err
	})
}
