// Package ledger runs the context ledger on the hub (Enterprise): its
// settings and taxonomies, how long its raw rows are kept and the dictionary
// of shared blocks. What the rows mean is in models/ledger.go.
package ledger

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/switches"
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

// ChatRecordDays is how many days of llm_chat_records the ledger needs: a
// session is computed from them a last time when its raw rows expire, which can
// take giveUpAfter longer, and one day because a cutoff is not on a day's start.
// It leaves out expiryGrace: spend anomalies need more days than the longest
// retention here gives.
func ChatRecordDays(db *gorm.DB) (int, error) {
	s, err := Settings(db)
	return s.RetentionDays + int(giveUpAfter/(24*time.Hour)) + 1, err
}

// Optional are settings that Save changes only when they are given.
type Optional struct {
	// TaxonomyVersionID is the version edges classify by: a published one, or 0
	// for the starter taxonomy's current one.
	TaxonomyVersionID *uint
	// ClassifierLLMID is the decision model for blocks the rules leave open, 0
	// for none. ClassifierSample is the share of them it is asked about, above 0
	// and up to 1 with a classifier.
	ClassifierLLMID  *uint
	ClassifierSample *float64
	// Archive is where raw rows are archived before they expire. An empty
	// one switches it off, whatever is stored. Its ID is ignored.
	Archive *models.LedgerArchive
}

// Save switches the ledger on or off and sets its retention and what more is
// given. It returns the settings in effect before and after; the others are
// kept.
func Save(db *gorm.DB, enabled bool, retentionDays int, more Optional) (before, after models.LedgerSettings, err error) {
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
		if more.TaxonomyVersionID != nil {
			if err := publishedVersion(tx, *more.TaxonomyVersionID); err != nil {
				return err
			}
			set["taxonomy_version_id"] = *more.TaxonomyVersionID
		}
		if err := more.classifier(tx, before, set); err != nil {
			return err
		}
		if err := more.archive(before, set); err != nil {
			return err
		}
		if err := tx.Model(&models.LedgerSettings{ID: 1}).Updates(set).Error; err != nil {
			return err
		}
		after, err = Settings(tx)
		return err
	})
	return before, after, err
}

// classifier adds the changes of the classifier to set, or refuses them.
func (o Optional) classifier(db *gorm.DB, now models.LedgerSettings, set map[string]any) error {
	if o.ClassifierLLMID == nil && o.ClassifierSample == nil {
		return nil // also when the LLM has become unusable since
	}
	chosen, sample := now.ClassifierLLMID != nil, now.ClassifierSample
	if o.ClassifierLLMID != nil {
		chosen = *o.ClassifierLLMID != 0
		set["classifier_llm_id"] = nil
		if chosen {
			llm, err := Classifier(db, *o.ClassifierLLMID)
			if err != nil {
				return err
			}
			if llm == nil {
				return fmt.Errorf("%w: classifier_llm_id must be an active LLM without a namespace whose default model is a decision model", ErrInvalidSettings)
			}
			set["classifier_llm_id"] = llm.ID
		}
	}
	if o.ClassifierSample != nil {
		sample = *o.ClassifierSample
		set["classifier_sample"] = sample
	}
	if sample < 0 || sample > 1 || chosen && sample == 0 {
		return fmt.Errorf("%w: classifier_sample must be above 0, up to 1", ErrInvalidSettings)
	}
	return nil
}

// Classifier returns the LLM with this id when it can classify blocks, else
// nil. It has to be in no namespace, so that every edge has it.
func Classifier(db *gorm.DB, id uint) (*models.LLM, error) {
	var found []models.LLM
	if err := db.Where("id = ?", id).Find(&found).Error; err != nil || len(found) == 0 {
		return nil, err
	}
	if !canClassify(&found[0]) {
		return nil, nil
	}
	return &found[0], nil
}

func canClassify(llm *models.LLM) bool {
	return llm.Active && llm.Namespace == "" && hasDecisionModel(llm)
}

func hasDecisionModel(llm *models.LLM) bool {
	return llm.DefaultModel != "" && slices.Contains(switches.ModelCapabilities(llm.Vendor, llm.DefaultModel), "decisions")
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
