// Package retention keeps how long chat records, proxy logs and compliance
// events are stored, and refuses periods other features can't work with. By
// default everything is kept.
package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// maxDays keeps the arithmetic with dates in range.
const maxDays = 36500

var (
	// ErrInvalid is wrapped by what Save refuses.
	ErrInvalid = errors.New("invalid retention setting")
	// ErrNotConfirmed is returned for a period that needs Change.Confirm. It wraps
	// ErrInvalid.
	ErrNotConfirmed = fmt.Errorf("%w: it deletes records that can't be restored, which has to be confirmed (confirm: true)", ErrInvalid)
	// ErrChanged is returned when the setting was saved since Change.Seen.
	ErrChanged = errors.New("the retention setting was changed since it was read")
)

// Service reads and saves the settings, seals days (seal.go) and deletes what
// has expired (purge.go).
type Service struct {
	db   *gorm.DB
	conf config.PerformanceConfig
	wait func(context.Context, time.Duration) error // sleep, except in tests
	// now is the time that decides what has expired; in a pass, see pass.
	now   func() time.Time
	clock func() reading // readClock, except in tests
	watch *clockWatch
	// lateAfter is how long after a seal AddLate moves nothing: reportTime,
	// except in tests.
	lateAfter time.Duration
	every     time.Duration // purgeInterval, except in tests
	checkFor  time.Duration // checkTime, except in tests
	node      string        // SetNode
	// previewTime is how long Preview searches: previewTime, except in tests.
	previewTime  time.Duration
	previewCount int64 // and that of records it counts
}

// New returns the service. conf says how long performance rollups are kept. Create
// the one that purges before this process stores any chat record, proxy log or
// compliance event (lookForNewest).
func New(db *gorm.DB, conf config.PerformanceConfig) *Service {
	s := &Service{db: db, conf: conf, wait: sleep, clock: readClock, watch: newClockWatch(readClock()), lateAfter: reportTime, every: purgeInterval, checkFor: checkTime, previewTime: previewTime, previewCount: previewCount}
	s.now = func() time.Time { return s.clock().wall }
	return s
}

// SetNode names this replica in retention_status. Call it before Start.
func (s *Service) SetNode(id string) { s.node = id }

// Settings returns the setting of every data set, in the order of
// models.RetentionDatasets. One that was never saved keeps everything.
func (s *Service) Settings(ctx context.Context) ([]models.RetentionSetting, error) {
	var stored []models.RetentionSetting
	if err := s.db.WithContext(ctx).Find(&stored).Error; err != nil {
		return nil, err
	}
	out := make([]models.RetentionSetting, len(models.RetentionDatasets))
	for i, dataset := range models.RetentionDatasets {
		out[i].Dataset = dataset
		for _, row := range stored {
			if row.Dataset == dataset {
				out[i] = row
			}
		}
	}
	return out, nil
}

// Change is a new setting for one data set.
type Change struct {
	Dataset models.RetentionDataset
	Days    *int // nil keeps everything
	// Confirm is the administrator's consent to the removal. A period needs it
	// when there was none or a longer one, and always for compliance events.
	Confirm bool
	By      *uint // User.ID
	// Seen is the UpdatedAt of the setting that the administrator changes, zero
	// for one that was never saved. Nil doesn't look for other changes.
	Seen *time.Time
}

// Saved is a setting before and after Save.
type Saved struct{ Before, After models.RetentionSetting }

// Save stores a setting. It refuses a period below the data set's minimum
// (Limits), and names what needs it.
func (s *Service) Save(ctx context.Context, c Change) (Saved, error) {
	if !slices.Contains(models.RetentionDatasets, c.Dataset) {
		return Saved{}, fmt.Errorf("%w: unknown data set %q", ErrInvalid, c.Dataset)
	}
	if c.Days != nil {
		if _, err := s.allowed(ctx, c.Dataset, *c.Days); err != nil {
			return Saved{}, err
		}
	}
	var out Saved
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The row has to exist to be locked, so that two that save at once compare
		// with what the other has stored. SQLite is locked by the write.
		first := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.RetentionSetting{Dataset: c.Dataset})
		if first.Error != nil {
			return first.Error
		}
		out.Before = models.RetentionSetting{Dataset: c.Dataset}
		if first.RowsAffected == 0 {
			locked := tx
			if isPostgres(tx) {
				locked = tx.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := locked.First(&out.Before, "dataset = ?", c.Dataset).Error; err != nil {
				return err
			}
		}
		if c.Seen != nil && !c.Seen.Equal(out.Before.UpdatedAt) {
			return ErrChanged
		}
		row := models.RetentionSetting{Dataset: c.Dataset, RetentionDays: c.Days, UpdatedBy: c.By}
		if c.Days != nil {
			switch {
			case c.Confirm:
				now := time.Now().UTC()
				row.ConfirmedAt = &now
			case needsConfirmation(out.Before, *c.Days):
				return ErrNotConfirmed
			default:
				row.ConfirmedAt = out.Before.ConfirmedAt
			}
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error; err != nil {
			return err
		}
		// Again, for the time as the database has it: Seen is compared with it.
		return tx.First(&out.After, "dataset = ?", c.Dataset).Error
	})
	if err != nil {
		return Saved{}, err
	}
	return out, nil
}

// needsConfirmation says whether a period of days can delete more than the setting
// before did.
func needsConfirmation(before models.RetentionSetting, days int) bool {
	below := confirmBelow(before)
	return below == nil || days < *below
}

// confirmBelow is the period below which a new one has to be confirmed; nil when
// each has to be.
func confirmBelow(before models.RetentionSetting) *int {
	kept, ok := daysInEffect(before, 0)
	if !ok || before.Dataset == models.RetentionComplianceEvents {
		return nil
	}
	return &kept
}

// allowed returns the limits of a data set, and ErrInvalid for a period that can't
// be set.
func (s *Service) allowed(ctx context.Context, dataset models.RetentionDataset, days int) (Limits, error) {
	limits, err := s.Limits(ctx, dataset)
	if err != nil {
		return Limits{}, err
	}
	if days < limits.Minimum {
		return Limits{}, fmt.Errorf("%w: %s must be kept for at least %d days%s", ErrInvalid, dataset, limits.Minimum, limits.because())
	}
	if days > maxDays {
		return Limits{}, fmt.Errorf("%w: retention_days must be at most %d", ErrInvalid, maxDays)
	}
	return limits, nil
}

// daysInEffect is how long a data set is kept by its setting and its minimum; ok
// is false when everything is kept.
func daysInEffect(setting models.RetentionSetting, minimum int) (days int, ok bool) {
	if setting.RetentionDays == nil || *setting.RetentionDays <= 0 || setting.Dataset == models.RetentionComplianceEvents && setting.ConfirmedAt == nil {
		return 0, false
	}
	return max(*setting.RetentionDays, minimum), true
}
