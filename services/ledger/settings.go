// Package ledger runs the context ledger on the hub (Enterprise): its
// settings and taxonomies, how long its raw rows are kept and the dictionary
// of shared blocks. What the rows mean is in models/ledger.go.
package ledger

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// Days the raw ledger is kept on Postgres.
	defaultRetentionDays = 7
	maxRetentionDays     = 30
	// SQLite has no partitions to drop and one writer, so it keeps less.
	maxRetentionDaysSQLite = 3
)

// ErrInvalidSettings is wrapped by what Save refuses.
var ErrInvalidSettings = errors.New("invalid context ledger settings")

func isSQLite(db *gorm.DB) bool { return db.Dialector.Name() != "postgres" }

// MaxRetentionDays is the longest retention this database allows.
func MaxRetentionDays(db *gorm.DB) int {
	if isSQLite(db) {
		return maxRetentionDaysSQLite
	}
	return maxRetentionDays
}

// Settings are the settings in effect. Without stored ones the ledger is off.
// A stored retention above the database's limit counts as the limit: the
// table's default is, on SQLite, and so is a value that came from Postgres.
func Settings(db *gorm.DB) (models.LedgerSettings, error) {
	var stored []models.LedgerSettings
	if err := db.Where("id = ?", 1).Find(&stored).Error; err != nil {
		return models.LedgerSettings{}, err
	}
	s := models.LedgerSettings{ID: 1}
	if len(stored) > 0 {
		s = stored[0]
	}
	if s.RetentionDays < 1 {
		s.RetentionDays = defaultRetentionDays
	}
	s.RetentionDays = min(s.RetentionDays, MaxRetentionDays(db))
	return s, nil
}

// Save switches the ledger on or off and sets its retention and, unless
// taxonomyVersion is nil, the taxonomy version edges classify by: a published
// one, or 0 for the starter taxonomy's current one. It returns the settings in
// effect before and after; the others are kept.
func Save(db *gorm.DB, enabled bool, retentionDays int, taxonomyVersion *uint) (before, after models.LedgerSettings, err error) {
	if limit := MaxRetentionDays(db); retentionDays < 1 || retentionDays > limit {
		where := ""
		if isSQLite(db) {
			where = " on SQLite"
		}
		return before, after, fmt.Errorf("%w: retention_days must be between 1 and %d%s", ErrInvalidSettings, limit, where)
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		// The row has to exist to be locked, so that before is what this
		// save replaces also when two run at once.
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&models.LedgerSettings{ID: 1, RetentionDays: min(defaultRetentionDays, MaxRetentionDays(tx))}).Error; err != nil {
			return err
		}
		if before, err = Settings(forUpdate(tx)); err != nil {
			return err
		}
		set := map[string]any{"enabled": enabled, "retention_days": retentionDays}
		if taxonomyVersion != nil {
			if err := publishedVersion(tx, *taxonomyVersion); err != nil {
				return err
			}
			set["taxonomy_version_id"] = *taxonomyVersion
		}
		if err := tx.Model(&models.LedgerSettings{ID: 1}).Updates(set).Error; err != nil {
			return err
		}
		after, err = Settings(tx)
		return err
	})
	return before, after, err
}

// publishedVersion refuses a taxonomy version edges can't classify by. A
// published one is never removed.
func publishedVersion(db *gorm.DB, id uint) error {
	if id == 0 {
		return nil
	}
	var n int64
	if err := db.Model(&models.TaxonomyVersion{}).Where("id = ? AND published_at IS NOT NULL", id).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: taxonomy_version_id %d is not a published version", ErrInvalidSettings, id)
	}
	return nil
}
