package spendanomaly

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// floorLookback is how far back the org totals behind the scaled floors go.
const floorLookback = 7 * 24 * time.Hour

// ScaledFloors is the FloorProvider: per currency, the cost floors scaled to
// the org's spend over the last 7 days (detect.CostFloors), or the
// administrator's override. Every run recomputes them (Refresh) and the
// result is cached for GET settings (EC-38).
//
// Overrides are stored in currency units (spend_anomaly_settings); this is
// the one place they are converted to cost ×10000.
type ScaledFloors struct {
	db       *gorm.DB
	settings SettingsSource

	mu     sync.RWMutex
	cached map[string]Floors
}

var _ FloorProvider = (*ScaledFloors)(nil)

// NewFloorProvider returns the floor provider on db. A nil settings source
// means no overrides.
func NewFloorProvider(db *gorm.DB, settings SettingsSource) *ScaledFloors {
	return &ScaledFloors{db: db, settings: settings}
}

// Refresh recomputes the floors in effect at now for every currency with
// org spend in the last 7 days or an override, and caches them.
func (f *ScaledFloors) Refresh(ctx context.Context, now time.Time) (map[string]Floors, error) {
	var overrides map[string]models.SpendAnomalyFloorOverride
	if f.settings != nil {
		s, err := f.settings.Settings(ctx)
		if err != nil {
			return nil, fmt.Errorf("load spend anomaly settings: %w", err)
		}
		overrides = s.FloorOverrides
	}
	hourly, daily, err := f.orgTotals(ctx, now.UTC())
	if err != nil {
		return nil, err
	}
	currencies := map[string]bool{}
	for c := range hourly {
		currencies[c] = true
	}
	for c := range overrides {
		currencies[normaliseCurrency(c)] = true
	}
	out := make(map[string]Floors, len(currencies))
	for c := range currencies {
		out[c] = detect.CostFloors(hourly[c], daily[c], overrideFor(overrides, c))
	}
	f.mu.Lock()
	f.cached = out
	f.mu.Unlock()
	return out, nil
}

// Floors returns one currency's floors from the last Refresh, the minimum
// floors (with any override) for a currency it has not seen, and computes
// them at the current time when nothing was refreshed yet.
func (f *ScaledFloors) Floors(ctx context.Context, currency string) (Floors, error) {
	all, err := f.InEffect(ctx)
	if err != nil {
		return Floors{}, err
	}
	if fl, ok := all[normaliseCurrency(currency)]; ok {
		return fl, nil
	}
	return detect.CostFloors(nil, nil, nil), nil
}

// InEffect returns the floors of the last Refresh, computing them at the
// current time when no run has refreshed them yet.
func (f *ScaledFloors) InEffect(ctx context.Context) (map[string]Floors, error) {
	f.mu.RLock()
	cached := f.cached
	f.mu.RUnlock()
	if cached != nil {
		return cached, nil
	}
	return f.Refresh(ctx, time.Now())
}

// orgTotals returns, per currency, the org's hourly totals (every hour of the
// last 7 days, 0 where nothing was spent) and its daily totals for the same
// days.
func (f *ScaledFloors) orgTotals(ctx context.Context, now time.Time) (map[string][]float64, map[string][]float64, error) {
	end := now.Truncate(time.Hour)
	start := end.Add(-floorLookback)
	rows, err := f.db.WithContext(ctx).Model(&models.SpendRollupHour{}).
		Select("hour, currency, cost").
		Where("scope_type = ? AND scope_id = 0 AND hour >= ? AND hour < ?", string(ScopeOrg), start, end).
		Rows()
	if err != nil {
		return nil, nil, fmt.Errorf("load org spend for floors: %w", err)
	}
	defer rows.Close()
	byHour := map[string]map[time.Time]float64{}
	for rows.Next() {
		var at any
		var currency string
		var cost float64
		if err := rows.Scan(&at, &currency, &cost); err != nil {
			return nil, nil, fmt.Errorf("read org spend for floors: %w", err)
		}
		h, err := dbTime(at)
		if err != nil {
			return nil, nil, err
		}
		if byHour[currency] == nil {
			byHour[currency] = map[time.Time]float64{}
		}
		byHour[currency][h] += cost
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	hourly := map[string][]float64{}
	daily := map[string][]float64{}
	for c, m := range byHour {
		days := map[time.Time]float64{}
		for h := start; h.Before(end); h = h.Add(time.Hour) {
			v := m[h]
			hourly[c] = append(hourly[c], v)
			days[h.Truncate(24*time.Hour)] += v
		}
		keys := make([]time.Time, 0, len(days))
		for d := range days {
			keys = append(keys, d)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })
		for _, d := range keys {
			daily[c] = append(daily[c], days[d])
		}
	}
	return hourly, daily, nil
}

// overrideFor converts a currency's override from currency units to cost
// ×10000.
func overrideFor(overrides map[string]models.SpendAnomalyFloorOverride, currency string) *detect.FloorOverride {
	for c, o := range overrides {
		if normaliseCurrency(c) != currency {
			continue
		}
		out := &detect.FloorOverride{}
		if o.Hourly != nil {
			v := *o.Hourly * detect.CostScale
			out.Hourly = &v
		}
		if o.Daily != nil {
			v := *o.Daily * detect.CostScale
			out.Daily = &v
		}
		return out
	}
	return nil
}
