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
	// ErrNotConfirmed is returned for a period for compliance events without
	// Change.Confirm. It wraps ErrInvalid.
	ErrNotConfirmed = fmt.Errorf("%w: removing compliance events has to be confirmed (confirm: true)", ErrInvalid)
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
}

// New returns the service. conf says how long performance rollups are kept. Create
// the one that purges before this process stores any chat record, proxy log or
// compliance event (lookForNewest).
func New(db *gorm.DB, conf config.PerformanceConfig) *Service {
	s := &Service{db: db, conf: conf, wait: sleep, clock: readClock, watch: newClockWatch(readClock()), lateAfter: reportTime, every: purgeInterval}
	s.now = func() time.Time { return s.clock().wall }
	return s
}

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
	// Confirm is the administrator's consent to the removal. Compliance events
	// need it for any period.
	Confirm bool
	By      *uint // User.ID
}

// Save stores a setting. It refuses a period below the data set's minimum
// (Limits), and names what needs it.
func (s *Service) Save(ctx context.Context, c Change) (models.RetentionSetting, error) {
	if !slices.Contains(models.RetentionDatasets, c.Dataset) {
		return models.RetentionSetting{}, fmt.Errorf("%w: unknown data set %q", ErrInvalid, c.Dataset)
	}
	row := models.RetentionSetting{Dataset: c.Dataset, RetentionDays: c.Days, UpdatedBy: c.By}
	if c.Days != nil {
		limits, err := s.Limits(ctx, c.Dataset)
		if err != nil {
			return models.RetentionSetting{}, err
		}
		if *c.Days < limits.Minimum {
			return models.RetentionSetting{}, fmt.Errorf("%w: %s must be kept for at least %d days%s", ErrInvalid, c.Dataset, limits.Minimum, limits.because())
		}
		if *c.Days > maxDays {
			return models.RetentionSetting{}, fmt.Errorf("%w: retention_days must be at most %d", ErrInvalid, maxDays)
		}
		if c.Dataset == models.RetentionComplianceEvents && !c.Confirm {
			return models.RetentionSetting{}, ErrNotConfirmed
		}
		if c.Confirm {
			now := time.Now().UTC()
			row.ConfirmedAt = &now
		}
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error
	return row, err
}
