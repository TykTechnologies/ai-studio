package detect

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usd converts dollars to cost units (×10000).
func usd(d float64) float64 { return d * CostScale }

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestRobustEvaluateInvalidInput(t *testing.T) {
	ok := Input{Actual: 1, Samples: []float64{1}, Floor: 1, Sensitivity: SensitivityMedium}
	cases := []struct {
		name string
		mut  func(*Input)
	}{
		{"unknown sensitivity", func(in *Input) { in.Sensitivity = "extreme" }},
		{"empty sensitivity", func(in *Input) { in.Sensitivity = "" }},
		{"zero floor", func(in *Input) { in.Floor = 0 }},
		{"negative floor", func(in *Input) { in.Floor = -1 }},
		{"NaN floor", func(in *Input) { in.Floor = math.NaN() }},
		{"NaN actual", func(in *Input) { in.Actual = math.NaN() }},
		{"Inf sample", func(in *Input) { in.Samples = []float64{1, math.Inf(1)} }},
		{"no samples is not an idle scope", func(in *Input) { in.Samples = nil }},
		{"negative actual", func(in *Input) { in.Actual = -1 }},
		{"negative sample", func(in *Input) { in.Samples = []float64{1, -1} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := ok
			tc.mut(&in)
			_, err := Robust{}.Evaluate(in)
			require.ErrorIs(t, err, ErrInvalidInput)
		})
	}
	_, err := Robust{}.Evaluate(ok)
	require.NoError(t, err)
}

func TestRobustEvaluate(t *testing.T) {
	// samples: median 100, MAD 20 → z·1.4826·20 = 148.26 (low), 103.782
	// (medium), 74.13 (high); expected (100) dominates for high.
	spread := []float64{80, 100, 120, 100, 60, 140, 100}
	cases := []struct {
		name        string
		in          Input
		candidate   bool
		newActivity bool
		expected    float64
		band        float64
		excess      float64
		deviation   float64
		severity    Severity
		confidence  Confidence
	}{
		{
			name:     "low sensitivity: score dominates the band",
			in:       Input{Actual: 210, Samples: spread, Floor: 1, Sensitivity: SensitivityLow},
			expected: 100, band: 248.26, excess: 110, deviation: 110, confidence: ConfidenceNormal,
		},
		{
			name:      "medium sensitivity raises at 210",
			in:        Input{Actual: 210, Samples: spread, Floor: 1, Sensitivity: SensitivityMedium},
			candidate: true, expected: 100, band: 203.782, excess: 110, deviation: 110,
			severity: SeverityCritical, confidence: ConfidenceNormal, // excess 110 ≥ 10×floor 1
		},
		{
			name:     "medium sensitivity: 202 is in band",
			in:       Input{Actual: 202, Samples: spread, Floor: 1, Sensitivity: SensitivityMedium},
			expected: 100, band: 203.782, excess: 102, deviation: 102, confidence: ConfidenceNormal,
		},
		{
			name:      "high sensitivity: the 100% deviation gate dominates",
			in:        Input{Actual: 202, Samples: spread, Floor: 1, Sensitivity: SensitivityHigh},
			candidate: true, expected: 100, band: 200, excess: 102, deviation: 102,
			severity: SeverityCritical, confidence: ConfidenceNormal,
		},
		{
			name:     "floor dominates the band",
			in:       Input{Actual: 550, Samples: spread, Floor: 500, Sensitivity: SensitivityHigh},
			expected: 100, band: 600, excess: 450, deviation: 450, confidence: ConfidenceNormal,
		},
		{
			name:      "confidence passes through",
			in:        Input{Actual: 600, Samples: spread, Floor: 100, Sensitivity: SensitivityMedium, Confidence: ConfidenceLow},
			candidate: true, expected: 100, band: 203.782, excess: 500, deviation: 500,
			severity: SeverityHigh, confidence: ConfidenceLow,
		},
		{
			name:     "downward move is never a candidate (EC-14)",
			in:       Input{Actual: 0, Samples: spread, Floor: 1, Sensitivity: SensitivityHigh},
			expected: 100, band: 200, confidence: ConfidenceNormal,
		},
		{
			// AC6: an App at $0.20/h jumping to $1.50/h raises under the $1 floor.
			name:      "AC6: $0.20 → $1.50/h raises",
			in:        Input{Actual: usd(1.5), Samples: repeat(usd(0.2), 4), Floor: usd(1), Sensitivity: SensitivityMedium},
			candidate: true, expected: usd(0.2), band: usd(1.2), excess: usd(1.3), deviation: 650,
			severity: SeverityHigh, confidence: ConfidenceNormal,
		},
		{
			name:        "idle scope, MAD 0 and expected 0: no NaN, below 2×floor (EC-11, EC-37)",
			in:          Input{Actual: usd(1.9), Samples: repeat(0, 4), Floor: usd(1), Sensitivity: SensitivityHigh},
			newActivity: true, band: usd(2), excess: usd(1.9), confidence: ConfidenceNormal,
		},
		{
			name:      "idle scope at 2×floor is new activity",
			in:        Input{Actual: usd(2), Samples: repeat(0, 4), Floor: usd(1), Sensitivity: SensitivityMedium},
			candidate: true, newActivity: true, band: usd(2), excess: usd(2),
			severity: SeverityMedium, confidence: ConfidenceNormal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Robust{}.Evaluate(tc.in)
			require.NoError(t, err)
			assert.Equal(t, tc.candidate, v.Candidate, "candidate")
			assert.Equal(t, tc.newActivity, v.NewActivity, "new activity")
			assert.InDelta(t, tc.expected, v.Expected, 1e-6, "expected")
			assert.InDelta(t, tc.band, v.BandUpper, 1e-6, "band")
			assert.InDelta(t, tc.excess, v.Excess, 1e-6, "excess")
			assert.InDelta(t, tc.deviation, v.DeviationPct, 1e-6, "deviation")
			assert.Equal(t, tc.severity, v.Severity)
			assert.Equal(t, tc.confidence, v.Confidence)
			assert.Equal(t, tc.in.Floor, v.Floor)
			assert.Equal(t, tc.in.Actual, v.Actual)
			assert.Zero(t, v.Projected)
			assert.True(t, finite(v.Expected, v.BandUpper, v.Excess, v.DeviationPct), "no NaN/Inf")
		})
	}
}

// AC7: on an org spending $50k/day the hourly floor is ~$104, so a $40 excess
// on an App raises nothing.
func TestAC7LargeOrgSmallExcess(t *testing.T) {
	f := CostFloors(repeat(usd(50000.0/24), 168), repeat(usd(50000), 7), nil)
	v, err := Robust{}.Evaluate(Input{
		Actual: usd(140), Samples: repeat(usd(100), 4), Floor: f.Hourly, Sensitivity: SensitivityHigh,
	})
	require.NoError(t, err)
	assert.False(t, v.Candidate)
	assert.InDelta(t, usd(40), v.Excess, 1e-6)
}

// EC-7: each currency is judged on its own series and floors; a spike in one
// never makes the other a candidate.
func TestMultiCurrencyIndependence(t *testing.T) {
	floors := map[string]Floors{
		"USD": CostFloors(repeat(usd(10), 168), repeat(usd(240), 7), nil),
		"EUR": CostFloors(repeat(usd(1000), 168), repeat(usd(24000), 7), nil),
	}
	series := map[string]struct{ actual, base float64 }{
		"USD": {actual: usd(10), base: usd(10)},     // steady
		"EUR": {actual: usd(5000), base: usd(1000)}, // 5x spike
	}
	got := map[string]bool{}
	for cur, s := range series {
		v, err := Robust{}.Evaluate(Input{
			Actual: s.actual, Samples: repeat(s.base, 4), Floor: floors[cur].Hourly, Sensitivity: SensitivityMedium,
		})
		require.NoError(t, err)
		got[cur] = v.Candidate
	}
	assert.Equal(t, map[string]bool{"USD": false, "EUR": true}, got)
	assert.InDelta(t, usd(1), floors["USD"].Hourly, 1e-6)
	assert.InDelta(t, usd(50), floors["EUR"].Hourly, 1e-6)
}

func TestSeverityOf(t *testing.T) {
	cases := []struct {
		name                     string
		excess, floor, deviation float64
		want                     Severity
	}{
		{"just over the band", 1.5, 1, 150, SeverityMedium},
		{"4x floor", 4, 1, 0, SeverityHigh},
		{"400% deviation", 1, 1, 400, SeverityHigh},
		{"just under high", 3.99, 1, 399.9, SeverityMedium},
		{"10x floor", 10, 1, 0, SeverityCritical},
		{"1000% deviation", 1, 1, 1000, SeverityCritical},
		{"just under critical", 9.99, 1, 999.9, SeverityHigh},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, SeverityOf(tc.excess, tc.floor, tc.deviation))
		})
	}
}

func TestSensitivityZ(t *testing.T) {
	for s, want := range map[Sensitivity]float64{SensitivityLow: 5.0, SensitivityMedium: 3.5, SensitivityHigh: 2.5} {
		z, ok := s.Z()
		assert.True(t, ok)
		assert.Equal(t, want, z, s)
	}
	_, ok := Sensitivity("x").Z()
	assert.False(t, ok)
}
