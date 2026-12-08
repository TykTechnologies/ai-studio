package detect

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flat is a profile spending usd(10) every hour (usd(240)/day).
func flat() [24]float64 {
	var p [24]float64
	for h := range p {
		p[h] = usd(10)
	}
	return p
}

// business spends only 08:00–18:00 (10 hours).
func business() [24]float64 {
	var p [24]float64
	for h := 8; h < 18; h++ {
		p[h] = usd(24)
	}
	return p
}

func TestHourProfile(t *testing.T) {
	var hours [24][]float64
	hours[0] = []float64{1, 2, 3}
	hours[5] = []float64{4, 8}
	p := HourProfile(hours)
	assert.Equal(t, 2.0, p[0])
	assert.Equal(t, 6.0, p[5])
	assert.Equal(t, 0.0, p[23])
}

func TestExpectedShare(t *testing.T) {
	cases := []struct {
		name    string
		profile [24]float64
		elapsed float64
		want    float64
	}{
		{"flat, 6h", flat(), 6, 0.25},
		{"flat, fractional hour", flat(), 6.5, 6.5 / 24},
		{"business, before opening", business(), 8, 0},
		{"business, 3h into the day", business(), 11, 0.3},
		{"business, after close", business(), 20, 1},
		{"empty profile: linear fallback", [24]float64{}, 12, 0.5},
		{"clamped below 0", flat(), -3, 0},
		{"clamped above 24", flat(), 30, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.InDelta(t, tc.want, ExpectedShare(tc.profile, tc.elapsed), 1e-9)
		})
	}
}

// AC4: the early signal projects the day from its profile.
func TestEvaluateEarly(t *testing.T) {
	floors := Floors{Hourly: usd(1), Daily: usd(5)}
	daily := repeat(usd(240), 4)
	cases := []struct {
		name      string
		soFar     float64
		profile   [24]float64
		elapsed   float64
		ok        bool
		candidate bool
		projected float64
	}{
		{name: "early in the day: skipped under 15% share", soFar: usd(200), profile: flat(), elapsed: 3},
		{name: "business profile before opening: skipped", soFar: usd(50), profile: business(), elapsed: 9},
		{
			name: "mid-day spike projects over the band", soFar: usd(300), profile: flat(), elapsed: 12,
			ok: true, candidate: true, projected: usd(600),
		},
		{
			name: "mid-day on track", soFar: usd(130), profile: flat(), elapsed: 12,
			ok: true, projected: usd(260),
		},
		{
			name: "business profile: 2h of opening at 3x pace", soFar: usd(150), profile: business(), elapsed: 10,
			ok: true, candidate: true, projected: usd(750),
		},
		{
			name: "empty profile: linear fallback", soFar: usd(300), profile: [24]float64{}, elapsed: 12,
			ok: true, candidate: true, projected: usd(600),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, ok, err := EvaluateEarly(Robust{}, EarlyInput{
				SoFar: tc.soFar, Profile: tc.profile, ElapsedHours: tc.elapsed,
				DailySamples: daily, Floors: floors, Sensitivity: SensitivityMedium,
			})
			require.NoError(t, err)
			require.Equal(t, tc.ok, ok)
			if !ok {
				return
			}
			assert.Equal(t, tc.candidate, v.Candidate)
			assert.InDelta(t, tc.projected, v.Projected, 1e-6)
			assert.Equal(t, tc.soFar, v.Actual)
			assert.InDelta(t, usd(480), v.BandUpper, 1e-6)
			assert.Equal(t, floors.Daily, v.Floor)
		})
	}
}

func TestEvaluateEarlyNeedsHourlyFloorSoFar(t *testing.T) {
	// An idle scope (daily expected 0) with $0.60 by noon projects $1.20, but
	// a projection is only raised once so_far reaches the hourly floor.
	v, ok, err := EvaluateEarly(Robust{}, EarlyInput{
		SoFar: usd(0.6), ElapsedHours: 12, DailySamples: repeat(0, 4),
		Floors: Floors{Hourly: usd(1), Daily: usd(0.5)}, Sensitivity: SensitivityMedium,
	})
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, v.Candidate)
	assert.Empty(t, v.Severity)
	assert.InDelta(t, usd(1.2), v.Projected, 1e-6)
}

func TestNewSpenderInvalid(t *testing.T) {
	for _, floor := range []float64{0, -1, math.NaN()} {
		_, err := NewSpender(time.Hour, usd(60), floor, false)
		require.ErrorIs(t, err, ErrInvalidInput, "floor %v", floor)
	}
	_, err := NewSpender(time.Hour, math.Inf(1), usd(5), false)
	require.ErrorIs(t, err, ErrInvalidInput)
}

func TestEvaluateEarlyErrors(t *testing.T) {
	_, _, err := EvaluateEarly(Robust{}, EarlyInput{SoFar: math.NaN(), Profile: flat(), ElapsedHours: 1, Floors: Floors{Hourly: 1, Daily: 1}, Sensitivity: SensitivityMedium})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, _, err = EvaluateEarly(Robust{}, EarlyInput{SoFar: 1, Profile: flat(), ElapsedHours: 12, DailySamples: []float64{1}, Floors: Floors{Hourly: 1, Daily: 1}, Sensitivity: "x"})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, _, err = EvaluateEarly(Robust{}, EarlyInput{SoFar: 1, Profile: flat(), ElapsedHours: 12, Floors: Floors{Hourly: 1, Daily: 1}, Sensitivity: SensitivityMedium})
	require.ErrorIs(t, err, ErrInvalidInput, "no daily baseline")

	ok := EarlyInput{SoFar: 1, Profile: flat(), ElapsedHours: 12, DailySamples: []float64{1}, Floors: Floors{Hourly: 1, Daily: 1}, Sensitivity: SensitivityMedium}
	_, _, err = EvaluateEarly(nil, ok)
	require.ErrorIs(t, err, ErrInvalidInput, "nil Detector")
	for _, bad := range []func(*EarlyInput){
		func(in *EarlyInput) { in.SoFar = -1 },
		func(in *EarlyInput) { in.ElapsedHours = math.NaN() },
		func(in *EarlyInput) { in.ElapsedHours = -1 },
		func(in *EarlyInput) { in.ElapsedHours = 25 },
		func(in *EarlyInput) { in.Floors.Hourly = 0 },
		func(in *EarlyInput) { in.Floors.Hourly = math.Inf(1) },
	} {
		in := ok
		bad(&in)
		_, _, err = EvaluateEarly(Robust{}, in)
		require.ErrorIs(t, err, ErrInvalidInput, "%+v", in)
	}
	_, _, err = EvaluateEarly(Robust{}, ok)
	require.NoError(t, err)
}

// AC9 / EC-39: the new-spender rule.
func TestNewSpender(t *testing.T) {
	cases := []struct {
		name      string
		history   time.Duration
		spend     float64
		floor     float64
		already   bool
		candidate bool
		severity  Severity
	}{
		{name: "under the daily floor", history: 3 * time.Hour, spend: usd(4.99), floor: usd(5)},
		{name: "at the daily floor", history: 3 * time.Hour, spend: usd(5), floor: usd(5), candidate: true, severity: SeverityMedium},
		{name: "far over the floor", history: time.Hour, spend: usd(60), floor: usd(5), candidate: true, severity: SeverityCritical},
		{name: "history reached 24h", history: 24 * time.Hour, spend: usd(60), floor: usd(5)},
		{name: "at most once per scope", history: time.Hour, spend: usd(60), floor: usd(5), already: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := NewSpender(tc.history, tc.spend, tc.floor, tc.already)
			require.NoError(t, err)
			assert.Equal(t, tc.candidate, v.Candidate)
			assert.Equal(t, tc.severity, v.Severity)
			assert.True(t, v.NewActivity)
			assert.Equal(t, ConfidenceLow, v.Confidence)
			assert.Equal(t, tc.spend, v.Actual)
			assert.Equal(t, tc.floor, v.Floor)
		})
	}
}
