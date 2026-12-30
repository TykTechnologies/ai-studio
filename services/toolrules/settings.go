package toolrules

import (
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// MaxRetentionDays is the longest that decisions can be kept.
const MaxRetentionDays = 365

// ErrRetention refuses a retention outside 1 to MaxRetentionDays.
var ErrRetention = fmt.Errorf("retention_days must be between 1 and %d", MaxRetentionDays)

// SaveRetention sets how many days decisions are kept, and returns the settings
// in effect before and after. The next pass of the retention applies it.
func SaveRetention(db *gorm.DB, days int) (before, after models.ToolDecisionSettings, err error) {
	if days < 1 || days > MaxRetentionDays {
		return before, after, ErrRetention
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		// The row has to exist to be locked, so that before is what this save
		// replaces, also when two run at once.
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&models.ToolDecisionSettings{ID: 1, RetentionDays: models.DefaultToolDecisionRetentionDays}).Error; err != nil {
			return err
		}
		q := tx
		if tx.Dialector.Name() == "postgres" {
			q = tx.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Take(&before, 1).Error; err != nil {
			return err
		}
		if before.RetentionDays < 1 { // models.ToolDecisionRetentionDays
			before.RetentionDays = models.DefaultToolDecisionRetentionDays
		}
		after = models.ToolDecisionSettings{ID: 1, RetentionDays: days}
		return tx.Save(&after).Error
	})
	return before, after, err
}

// Oldest is when the oldest stored decision was made, nil without one.
func Oldest(db *gorm.DB) (*time.Time, error) {
	var rows []models.ToolDecision
	if err := db.Select("decided_at").Order("decided_at").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	at := rows[0].DecidedAt.UTC()
	return &at, nil
}
