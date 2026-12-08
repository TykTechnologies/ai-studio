package detect

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// window is a Monday 14:00 UTC hour.
var window = time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)

// ageValue encodes a sample's age in days as its value, so tests can see
// which windows were picked.
func ageValue(start time.Time) float64 { return window.Sub(start).Hours() / 24 }

func daysAgo(ds ...int) []time.Time {
	out := make([]time.Time, len(ds))
	for i, d := range ds {
		out[i] = window.Add(-time.Duration(d) * day)
	}
	return out
}

func excludeDaysAgo(ds ...int) func(time.Time) bool {
	set := map[time.Time]bool{}
	for _, s := range daysAgo(ds...) {
		set[s] = true
	}
	return func(start time.Time) bool { return set[start] }
}

func TestSelectBaseline(t *testing.T) {
	cases := []struct {
		name     string
		gran     Granularity
		history  time.Duration // FirstSeen = window − history
		excluded func(time.Time) bool
		status   BaselineStatus
		starts   []time.Time
		conf     Confidence
	}{
		{name: "under 24h: new spender only (EC-9)", gran: GranularityHour, history: 23 * time.Hour, status: BaselineWarmingUp},
		{name: "first seen after the window", gran: GranularityHour, history: -time.Hour, status: BaselineWarmingUp},
		{
			name: "35 days: same hour of week, 4 weeks", gran: GranularityHour, history: 35 * day,
			status: BaselineReady, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "long history still takes 4 weeks", gran: GranularityHour, history: 400 * day,
			status: BaselineReady, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "daily: same weekday, 4 weeks", gran: GranularityDay, history: 30 * day,
			status: BaselineReady, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "21 days: 3 usable samples is enough", gran: GranularityHour, history: 21 * day,
			status: BaselineReady, starts: daysAgo(7, 14, 21), conf: ConfidenceNormal,
		},
		{
			name: "20 days: 2 samples fall back to 7 days, low (EC-32)", gran: GranularityHour, history: 20 * day,
			status: BaselineReady, starts: daysAgo(1, 2, 3, 4, 5, 6, 7), conf: ConfidenceLow,
		},
		{
			name: "under 14 days: fallback, low (EC-10)", gran: GranularityDay, history: 13 * day,
			status: BaselineReady, starts: daysAgo(1, 2, 3, 4, 5, 6, 7), conf: ConfidenceLow,
		},
		{
			name: "exactly 24h: the one sample is the first seen window", gran: GranularityHour, history: day,
			status: BaselineReady, starts: daysAgo(1), conf: ConfidenceLow,
		},
		{
			name: "no sample starts before first seen", gran: GranularityHour, history: 3*day - time.Hour,
			status: BaselineReady, starts: daysAgo(1, 2), conf: ConfidenceLow,
		},
		{
			// A scope first seen at 14:00 has a partial first day; the day
			// window starting before FirstSeen is not a sample.
			name: "daily: partial first day is skipped", gran: GranularityDay, history: 3*day - 14*time.Hour,
			status: BaselineReady, starts: daysAgo(1, 2), conf: ConfidenceLow,
		},
		{
			// AC13: the 7-day-old window leaves the next same-slot baseline;
			// at 14 days it is back (EC-13).
			name: "hourly: 7-day-old exclusion left out, 14-day-old re-enters (AC13, EC-13)", gran: GranularityHour, history: 35 * day,
			excluded: excludeDaysAgo(7, 14, 21, 28),
			status:   BaselineReady, starts: daysAgo(14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "daily: 7-day-old exclusion left out, 14-day-old re-enters (AC13, EC-13)", gran: GranularityDay, history: 35 * day,
			excluded: excludeDaysAgo(7, 14),
			status:   BaselineReady, starts: daysAgo(14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "excluding the 7-day-old sample of 3 drops to the fallback", gran: GranularityHour, history: 21 * day,
			excluded: excludeDaysAgo(7),
			status:   BaselineReady, starts: daysAgo(1, 2, 3, 4, 5, 6), conf: ConfidenceLow,
		},
		{
			name: "fallback samples are all excluded while flagged (EC-13)", gran: GranularityHour, history: 10 * day,
			excluded: excludeDaysAgo(2, 5, 7),
			status:   BaselineReady, starts: daysAgo(1, 3, 4, 6), conf: ConfidenceLow,
		},
		{
			// A young scope flagged on every recent day has no baseline; it
			// must not be judged as idle.
			name: "every fallback sample excluded: no samples", gran: GranularityHour, history: 10 * day,
			excluded: excludeDaysAgo(1, 2, 3, 4, 5, 6, 7),
			status:   BaselineNoSamples, conf: ConfidenceLow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := SelectBaseline(BaselineInput{
				Granularity: tc.gran, Window: window, FirstSeen: window.Add(-tc.history),
				Value: ageValue, Excluded: tc.excluded,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.status, b.Status)
			assert.Equal(t, tc.starts, b.Starts)
			assert.Equal(t, tc.conf, b.Confidence)
			require.Len(t, b.Samples, len(tc.starts))
			for i, s := range tc.starts {
				assert.Equal(t, ageValue(s), b.Samples[i])
			}
		})
	}
}

func TestSelectBaselineInvalid(t *testing.T) {
	first := window.Add(-30 * day)
	_, err := SelectBaseline(BaselineInput{Granularity: "week", Window: window, FirstSeen: first, Value: ageValue})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = SelectBaseline(BaselineInput{Granularity: GranularityHour, Window: window, FirstSeen: first})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = SelectBaseline(BaselineInput{Granularity: GranularityHour, Window: window, Value: ageValue})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = SelectBaseline(BaselineInput{Granularity: GranularityHour, FirstSeen: first, Value: ageValue})
	require.ErrorIs(t, err, ErrInvalidInput, "zero Window")
}
