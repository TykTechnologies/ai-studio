package detect

import "time"

// Tunables of the detection rules (DESIGN "Detection rules"). The values marked
// "product sign-off" are pending midsommar-clean-rnnk.19 and live only here.

// CostScale is the fixed-point scale of cost values (cost ×10000, as on
// llm_chat_records and spend_rollup_hours). Cost floors are in these units.
const CostScale = 10000

const (
	// zLow, zMedium and zHigh are the robust z-score thresholds per
	// sensitivity (product sign-off).
	zLow    = 5.0
	zMedium = 3.5
	zHigh   = 2.5

	// madToSigma scales the MAD to a normal-consistent standard deviation.
	madToSigma = 1.4826
	// madMedianFraction is the lower bound of MAD_eff relative to the median.
	madMedianFraction = 0.1
	// madEpsilon keeps MAD_eff above zero for an all-zero baseline.
	madEpsilon = 1e-9
	// idleFloorMultiple: a scope with expected 0 needs actual ≥ 2·floor.
	idleFloorMultiple = 2.0

	// Cost floors: hourly max($1, 5% of the org's median hourly total over 7
	// days), daily max($5, 5% of its median daily total).
	minHourlyCostFloor = 1 * CostScale
	minDailyCostFloor  = 5 * CostScale
	floorOrgFraction   = 0.05

	// Unpriced metric floors (product sign-off); daily floors are 24x.
	unpricedRequestsHourlyFloor = 50
	unpricedTokensHourlyFloor   = 50_000
	unpricedDailyMultiple       = 24

	// Severity bands (product sign-off): critical at ≥10x floor excess or
	// ≥1000% deviation, high at ≥4x or ≥400%, otherwise medium.
	criticalFloorMultiple = 10.0
	criticalDeviationPct  = 1000.0
	highFloorMultiple     = 4.0
	highDeviationPct      = 400.0

	// minExpectedShare: the early signal is skipped while less than 15% of the
	// day's expected spend should have happened.
	minExpectedShare = 0.15
)

const (
	// baselineWeeks is the number of same-hour-of-week (or same-weekday)
	// samples in the primary baseline.
	baselineWeeks = 4
	// minPrimarySamples: fewer usable primary samples fall back to 7 days.
	minPrimarySamples = 3
	// fallbackDays is the length of the low-confidence fallback baseline.
	fallbackDays = 7

	day  = 24 * time.Hour
	week = 7 * day

	// MinHistory: younger scopes are only checked by the new-spender rule.
	MinHistory = day
	// FullHistory: younger scopes use the 7-day fallback baseline.
	FullHistory = 14 * day
	// MaxHistory caps a scope's history (rollup retention).
	MaxHistory = 35 * day
	// ExclusionWindow: an anomalous, expected or muted window is left out of
	// a baseline while its start is at most this far before the evaluated
	// window's start (TAS-63 AC13, TAS-66 AC3, EC-13). One weekly cycle plus
	// slack for the hour, the grace period and run timing, so the window
	// drops out of exactly the next same-slot (hour-of-week or weekday)
	// baseline and of every 7-day fallback sample, then re-enters. A plain
	// 7-day cutoff would never exclude a same-slot sample, which is always
	// 7 days old or more. Lead decision pending product sign-off
	// (midsommar-clean-rnnk.19).
	ExclusionWindow = 8 * day
)

// Z returns the robust z threshold for the sensitivity and false for an
// unknown value.
func (s Sensitivity) Z() (float64, bool) {
	switch s {
	case SensitivityLow:
		return zLow, true
	case SensitivityMedium:
		return zMedium, true
	case SensitivityHigh:
		return zHigh, true
	}
	return 0, false
}
