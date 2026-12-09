package spendanomaly

import (
	"context"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
)

// SeriesPoint is one hour of a scope's series in one currency and metric:
// the actual amount, and the expected amount and band upper the detector
// computes for that hour from its baseline. Expected and BandUpper are nil
// for an hour without a ready baseline (warming up, no samples). Amounts are
// in the metric's unit, cost in currency units.
type SeriesPoint struct {
	Hour      time.Time `json:"hour"`
	Actual    float64   `json:"actual"`
	Expected  *float64  `json:"expected"`
	BandUpper *float64  `json:"band_upper"`
}

// HourlySeries returns the hours [from, to) of a scope's series, for an
// anomaly's chart. Each hour's expected amount and band are judged as an
// hourly run judges that hour now: the same baseline samples, exclusions,
// mutes, floors and sensitivity. Hours that have not ended yet are left out.
func (e *Evaluator) HourlySeries(ctx context.Context, scope Key, currency string, m Metric, from, to time.Time) ([]SeriesPoint, error) {
	now := time.Now().UTC()
	from, to = from.UTC().Truncate(hour), to.UTC()
	if end := now.Truncate(hour); to.After(end) {
		to = end
	}
	if !from.Before(to) {
		return []SeriesPoint{}, nil
	}
	settings, err := e.settings(ctx)
	if err != nil {
		return nil, err
	}
	// Only what this one series needs: no run context (first-seen of
	// every series, every name and price).
	rc := &runContext{at: now, sensitivity: detect.Sensitivity(settings.Sensitivity)}
	if _, ok := rc.sensitivity.Z(); !ok {
		rc.sensitivity = detect.SensitivityMedium
	}
	floors, err := e.seriesFloors(ctx, now, currency, m)
	if err != nil {
		return nil, err
	}
	floor, err := floors.For(detect.GranularityHour)
	if err != nil {
		return nil, err
	}
	// Every baseline sample of an hour lies within the 4 weeks before it.
	sampleFrom := from.Add(-4 * 7 * day)
	used, err := loadScopeHours(ctx, e, scope, currency, sampleFrom, to)
	if err != nil {
		return nil, err
	}
	ex, err := e.loadExclusions(ctx, sampleFrom.Add(-day), to)
	if err != nil {
		return nil, err
	}
	if e.cfg.Mutes != nil {
		// A mute matters only where it overlaps a sample in [sampleFrom, to).
		if rc.mutes, err = e.cfg.Mutes.Overlapping(ctx, sampleFrom, to); err != nil {
			return nil, fmt.Errorf("load spend anomaly mutes: %w", err)
		}
	}
	first, seen, err := loadSeriesFirstSeen(ctx, e, scope, currency)
	if err != nil {
		return nil, err
	}
	scale := 1.0
	if m == detect.MetricCost {
		scale = 1.0 / costScale
	}
	out := []SeriesPoint{}
	for h := from; h.Before(to); h = h.Add(hour) {
		p := SeriesPoint{Hour: h, Actual: used[h].of(m) * scale}
		if seen && first.Before(h.Add(hour)) {
			bl, err := detect.SelectBaseline(detect.BaselineInput{
				Granularity: detect.GranularityHour, Window: h, FirstSeen: first,
				Value:    func(t time.Time) float64 { return used[t].Cost },
				Excluded: func(t time.Time) bool { return rc.excluded(ex, scope, detect.GranularityHour, t, hour) },
			})
			if err != nil {
				return nil, err
			}
			// A negative amount in the hour or its baseline leaves expected
			// and band empty, as a run skips such a series (skipNegative).
			base := make([]usage, 0, len(bl.Starts)+1)
			for _, t := range bl.Starts {
				base = append(base, used[t])
			}
			if bl.Status == detect.BaselineReady && !negative(append(base, used[h])...) {
				samples := make([]float64, len(bl.Starts))
				for i, t := range bl.Starts {
					samples[i] = used[t].of(m)
				}
				v, err := e.cfg.Detector.Evaluate(detect.Input{
					Actual: used[h].of(m), Samples: samples, Floor: floor, Sensitivity: rc.sensitivity, Confidence: bl.Confidence,
				})
				if err != nil {
					return nil, err
				}
				expected, band := v.Expected*scale, v.BandUpper*scale
				p.Expected, p.BandUpper = &expected, &band
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// seriesFloors returns the floors in effect now for one currency and
// metric: cost floors recomputed from the org totals and the settings'
// overrides (one indexed read of org rollups, no aggregate), the unpriced
// floors otherwise.
func (e *Evaluator) seriesFloors(ctx context.Context, now time.Time, currency string, m Metric) (Floors, error) {
	if m != detect.MetricCost {
		return detect.UnpricedFloors(m)
	}
	all, err := e.cfg.Floors.Refresh(ctx, now)
	if err != nil {
		return Floors{}, err
	}
	if f, ok := all[normaliseCurrency(currency)]; ok {
		return f, nil
	}
	return detect.CostFloors(nil, nil, nil), nil
}

// loadSeriesFirstSeen returns one series' first rollup hour, if it has any
// (a primary key prefix lookup).
func loadSeriesFirstSeen(ctx context.Context, e *Evaluator, scope Key, currency string) (time.Time, bool, error) {
	var first any
	err := e.cfg.DB.WithContext(ctx).Raw("SELECT MIN(hour) FROM spend_rollup_hours WHERE scope_type = ? AND scope_id = ? AND currency = ?",
		string(scope.Type), scope.ID, currency).Row().Scan(&first)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load first spend of %s %d: %w", scope.Type, scope.ID, err)
	}
	if first == nil {
		return time.Time{}, false, nil
	}
	t, err := dbTime(first)
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

// loadScopeHours returns one series' rollup hours in [from, to) by hour.
func loadScopeHours(ctx context.Context, e *Evaluator, scope Key, currency string, from, to time.Time) (map[time.Time]usage, error) {
	var rows []models.SpendRollupHour
	if err := e.cfg.DB.WithContext(ctx).
		Where("scope_type = ? AND scope_id = ? AND currency = ? AND hour >= ? AND hour < ?", string(scope.Type), scope.ID, currency, from, to).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load spend rollups of %s %d: %w", scope.Type, scope.ID, err)
	}
	out := make(map[time.Time]usage, len(rows))
	for _, r := range rows {
		out[r.Hour.UTC()] = usage{Cost: r.Cost, Tokens: float64(r.PromptTokens + r.ResponseTokens), Requests: float64(r.Requests)}
	}
	return out, nil
}

// AmountScale converts a stored amount of metric to the API's unit: cost
// leaves its ×10000 unit for currency units, tokens and requests are kept.
func AmountScale(metric string) float64 {
	if metric == string(detect.MetricCost) {
		return 1.0 / costScale
	}
	return 1
}
