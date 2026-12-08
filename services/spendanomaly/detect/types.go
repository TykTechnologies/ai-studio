// Package detect holds the spend anomaly statistics: baselines, the band,
// floors, projection, driver and severity. It is pure Go with no database
// access; package spendanomaly loads the rollups and calls it.
//
// The string values of the types here are the values stored on
// models.SpendAnomaly and carried in the cost.anomaly.* events.
package detect

// Sensitivity is the administrator's detection sensitivity.
type Sensitivity string

const (
	SensitivityLow    Sensitivity = "low"
	SensitivityMedium Sensitivity = "medium"
	SensitivityHigh   Sensitivity = "high"
)

// Severity of an anomaly.
type Severity string

const (
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// Confidence is low when the baseline is the short fallback (under 14 days
// of history or too few usable samples), or for a new spender.
type Confidence string

const (
	ConfidenceNormal Confidence = "normal"
	ConfidenceLow    Confidence = "low"
)

// Driver is what moved the most against the baseline: request volume,
// tokens per request (size) or cost per token (mix).
type Driver string

const (
	DriverVolume  Driver = "volume"
	DriverSize    Driver = "size"
	DriverMix     Driver = "mix"
	DriverUnknown Driver = ""
)

// Granularity of an evaluated window.
type Granularity string

const (
	GranularityHour Granularity = "hour"
	GranularityDay  Granularity = "day"
)

// Metric is what is measured. Tokens and requests are evaluated only for
// scopes with no cost in the window and the baseline (unpriced).
type Metric string

const (
	MetricCost     Metric = "cost"
	MetricTokens   Metric = "tokens"
	MetricRequests Metric = "requests"
)

// FloorSource says where a floor in effect comes from.
type FloorSource string

const (
	FloorSourceScaled   FloorSource = "scaled"
	FloorSourceOverride FloorSource = "override"
)

// Floors are the minimum excess of one currency (or unpriced metric) that
// can raise an anomaly, per hour and per day. Cost floors are in
// LLMChatRecord.Cost units (currency × 10000).
type Floors struct {
	Hourly float64
	Daily  float64
	Source FloorSource
}

// Verdict is the evaluation of one window of one scope. Amounts are in the
// metric's unit (cost in currency × 10000). For an early signal, Actual is
// the spend so far, and Expected, BandUpper, Excess, DeviationPct and
// Severity refer to the projected day total (Projected).
type Verdict struct {
	// Candidate: the window breaches the band.
	Candidate bool
	// NewActivity: the scope was idle (expected 0); DeviationPct is then
	// meaningless and reported as new activity.
	NewActivity bool

	Expected  float64
	BandUpper float64
	Floor     float64
	Actual    float64
	// Projected is the projected day total of an early signal (else 0).
	Projected    float64
	Excess       float64
	DeviationPct float64

	Severity   Severity
	Confidence Confidence
	Driver     Driver
}
