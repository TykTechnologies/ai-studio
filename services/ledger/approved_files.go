package ledger

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// SaveRequireApprovedFiles says whether every instruction file that nobody
// approved opens an integrity alert. It returns the settings in effect before and
// after; the others are kept.
func SaveRequireApprovedFiles(db *gorm.DB, on bool) (before, after models.LedgerSettings, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		if before, err = lockedSettings(tx); err != nil {
			return err
		}
		if err := tx.Model(&models.LedgerSettings{ID: 1}).Update("require_approved_files", on).Error; err != nil {
			return err
		}
		after, err = Settings(tx)
		return err
	})
	return before, after, err
}

// lockedSettings are the settings that a save in tx replaces. The row has to exist
// to be locked, so that they are also right when two saves run at once.
func lockedSettings(tx *gorm.DB) (models.LedgerSettings, error) {
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&models.LedgerSettings{ID: 1, RetentionDays: min(defaultRetentionDays, MaxRetentionDays(tx))}).Error; err != nil {
		return models.LedgerSettings{}, err
	}
	return Settings(forUpdate(tx))
}
