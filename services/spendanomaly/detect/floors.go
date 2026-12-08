package detect

import (
	"fmt"
	"math"
)

// FloorOverride is an admin override of one currency's cost floors
// (spend_anomaly_settings.floor_overrides), in cost ×10000 units. A nil field
// keeps the scaled floor; the API rejects values ≤ 0 (EC-42).
type FloorOverride struct {
	Hourly *float64
	Daily  *float64
}

// CostFloors returns one currency's cost floors in effect: hourly
// max($1, 5% of the median of the org's hourly totals over the last 7 days),
// daily max($5, 5% of the median daily total). A set override field replaces
// the scaled floor and makes the source "override"; clearing the override
// restores the scaled floor (AC6–8, EC-38). Non-positive or non-finite
// override values are ignored so a floor is always a positive number.
func CostFloors(orgHourly, orgDaily []float64, override *FloorOverride) Floors {
	f := Floors{
		Hourly: math.Max(minHourlyCostFloor, floorOrgFraction*Median(orgHourly)),
		Daily:  math.Max(minDailyCostFloor, floorOrgFraction*Median(orgDaily)),
		Source: FloorSourceScaled,
	}
	if override == nil {
		return f
	}
	if v := override.Hourly; v != nil && *v > 0 && finite(*v) {
		f.Hourly, f.Source = *v, FloorSourceOverride
	}
	if v := override.Daily; v != nil && *v > 0 && finite(*v) {
		f.Daily, f.Source = *v, FloorSourceOverride
	}
	return f
}

// UnpricedFloors returns the fixed floors for token and request anomalies:
// 50 requests or 50k tokens per hour, 24x per day (product sign-off).
func UnpricedFloors(m Metric) (Floors, error) {
	var hourly float64
	switch m {
	case MetricRequests:
		hourly = unpricedRequestsHourlyFloor
	case MetricTokens:
		hourly = unpricedTokensHourlyFloor
	default:
		return Floors{}, fmt.Errorf("%w: no unpriced floor for metric %q", ErrInvalidInput, m)
	}
	return Floors{Hourly: hourly, Daily: hourly * unpricedDailyMultiple, Source: FloorSourceScaled}, nil
}

// Unpriced reports whether a scope is judged on tokens and requests instead
// of cost: its cost is 0 in the window and in every baseline sample (EC-1).
func Unpriced(windowCost float64, baselineCosts []float64) bool {
	if windowCost != 0 {
		return false
	}
	for _, c := range baselineCosts {
		if c != 0 {
			return false
		}
	}
	return true
}

// For returns the floor for a granularity.
func (f Floors) For(g Granularity) (float64, error) {
	switch g {
	case GranularityHour:
		return f.Hourly, nil
	case GranularityDay:
		return f.Daily, nil
	}
	return 0, fmt.Errorf("%w: unknown granularity %q", ErrInvalidInput, g)
}
