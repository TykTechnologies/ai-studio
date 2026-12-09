package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// TeamScopeActive reports whether Team anomalies are detected and Team
// scopes can be muted: Teams are an Enterprise feature that needs a valid
// license (EC-34). licenseValid is licensing.Service.IsValid; nil is no
// license.
func TeamScopeActive(licenseValid func() bool) bool {
	return group_access.IsFilteringEnabled() && licenseValid != nil && licenseValid()
}

// ErrInvalidSettings is returned for settings that cannot be stored; the
// message says which field and why.
var ErrInvalidSettings = errors.New("invalid spend anomaly settings")

// DefaultSettings are the settings without a stored row: enabled, medium
// sensitivity, no floor overrides.
func DefaultSettings() models.SpendAnomalySettings {
	return models.SpendAnomalySettings{
		ID:          models.SpendAnomalySettingsID,
		Enabled:     true,
		Sensitivity: string(detect.SensitivityMedium),
	}
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// ValidateSettings checks the sensitivity and the floor overrides: currency
// codes are ISO 4217 style, and an override is positive (null clears it,
// EC-42).
func ValidateSettings(s models.SpendAnomalySettings) error {
	switch detect.Sensitivity(s.Sensitivity) {
	case detect.SensitivityLow, detect.SensitivityMedium, detect.SensitivityHigh:
	default:
		return fmt.Errorf("%w: sensitivity must be low, medium or high", ErrInvalidSettings)
	}
	for cur, o := range s.FloorOverrides {
		if !currencyCode.MatchString(cur) {
			return fmt.Errorf("%w: floor override currency %q is not a three-letter code", ErrInvalidSettings, cur)
		}
		for name, v := range map[string]*float64{"hourly": o.Hourly, "daily": o.Daily} {
			if v != nil && !(*v > 0) {
				return fmt.Errorf("%w: the %s %s floor override must be greater than 0 (null clears it)", ErrInvalidSettings, cur, name)
			}
		}
	}
	return nil
}

// SettingsStore reads and writes the detection settings; it is the
// SettingsSource.
type SettingsStore struct {
	db  *gorm.DB
	now Clock
}

var _ SettingsSource = (*SettingsStore)(nil)

// NewSettingsStore returns the settings store on db.
func NewSettingsStore(db *gorm.DB) *SettingsStore {
	return &SettingsStore{db: db, now: time.Now}
}

// Settings implements SettingsSource: the stored row, or DefaultSettings.
func (s *SettingsStore) Settings(ctx context.Context) (models.SpendAnomalySettings, error) {
	row, err := s.Stored(ctx)
	if err != nil || row == nil {
		return DefaultSettings(), err
	}
	return *row, nil
}

// Stored returns the stored row, or nil when there is none.
func (s *SettingsStore) Stored(ctx context.Context) (*models.SpendAnomalySettings, error) {
	var row models.SpendAnomalySettings
	err := s.db.WithContext(ctx).Take(&row, models.SpendAnomalySettingsID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load spend anomaly settings: %w", err)
	}
	return &row, nil
}

// SettingsWrite is a change to the settings inside Write: it gets a copy of
// the row as stored (nil: none) and returns the row to store, that same
// copy to leave the row as it is, or nil to delete it (back to the
// defaults).
type SettingsWrite func(stored *models.SpendAnomalySettings) (*models.SpendAnomalySettings, error)

// Write changes the settings in one transaction, with the row locked. The
// new settings are validated. Switching detection on (from off, or by
// deleting a row that had it off) clears the evaluation watermarks, so the
// next run starts at the latest window and the off period raises no
// alerts (EC-23), and records enabled_since. It returns the settings now in
// effect.
func (s *SettingsStore) Write(ctx context.Context, change SettingsWrite) (models.SpendAnomalySettings, error) {
	var out models.SpendAnomalySettings
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row models.SpendAnomalySettings
		var stored *models.SpendAnomalySettings
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row, models.SpendAnomalySettingsID).Error
		switch {
		case err == nil:
			stored = &row
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return fmt.Errorf("load spend anomaly settings: %w", err)
		}
		was := DefaultSettings()
		if stored != nil {
			was = *stored
		}
		var before *models.SpendAnomalySettings
		if stored != nil {
			cp := *stored
			before = &cp
		}
		next, err := change(before)
		if err != nil {
			return err
		}
		if next != nil && next == before {
			out = *stored // unchanged: nothing is written
			return nil
		}
		if next == nil {
			if stored != nil {
				if err := tx.Delete(&models.SpendAnomalySettings{}, models.SpendAnomalySettingsID).Error; err != nil {
					return fmt.Errorf("delete spend anomaly settings: %w", err)
				}
			}
			out = DefaultSettings()
		} else {
			if err := ValidateSettings(*next); err != nil {
				return err
			}
			next.ID = models.SpendAnomalySettingsID
			if stored == nil {
				err = tx.Create(next).Error
			} else {
				next.CreatedAt = stored.CreatedAt
				err = tx.Save(next).Error
			}
			if err != nil {
				return fmt.Errorf("save spend anomaly settings: %w", err)
			}
			out = *next
		}
		if out.Enabled && !was.Enabled {
			return s.restartEvaluation(tx)
		}
		return nil
	})
	return out, err
}

// restartEvaluation clears the watermarks and records enabled_since.
func (s *SettingsStore) restartEvaluation(tx *gorm.DB) error {
	st := models.SpendAnomalyState{ID: models.SpendAnomalyStateID}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&st).Error; err != nil {
		return fmt.Errorf("create spend anomaly state: %w", err)
	}
	if err := tx.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).Updates(map[string]any{
		"hour_watermark": nil, "day_watermark": nil, "last_early_signal_at": nil,
		"enabled_since": s.now().UTC(),
	}).Error; err != nil {
		return fmt.Errorf("restart spend anomaly evaluation: %w", err)
	}
	return nil
}

// WarmingUp reports whether the rollup backfill has not finished, so
// baselines are still short.
func (s *SettingsStore) WarmingUp(ctx context.Context) (bool, error) {
	var st models.SpendAnomalyState
	err := s.db.WithContext(ctx).Take(&st, models.SpendAnomalyStateID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("load spend anomaly state: %w", err)
	}
	return st.BackfillDoneAt == nil, nil
}
