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
		if _, err := s.allowed(ctx, c.Dataset, *c.Days); err != nil {
			return models.RetentionSetting{}, err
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
