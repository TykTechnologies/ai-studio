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
		history  time.Duration
		excluded func(time.Time) bool
		ok       bool
		starts   []time.Time
		conf     Confidence
	}{
		{name: "under 24h: new spender only (EC-9)", gran: GranularityHour, history: 23 * time.Hour},
		{
			name: "35 days: same hour of week, 4 weeks", gran: GranularityHour, history: 35 * day,
			ok: true, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "history capped at 35 days", gran: GranularityHour, history: 400 * day,
			ok: true, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "daily: same weekday, 4 weeks", gran: GranularityDay, history: 30 * day,
			ok: true, starts: daysAgo(7, 14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "21 days: 3 usable samples is enough", gran: GranularityHour, history: 21 * day,
			ok: true, starts: daysAgo(7, 14, 21), conf: ConfidenceNormal,
		},
		{
			name: "20 days: 2 samples fall back to 7 days, low (EC-32)", gran: GranularityHour, history: 20 * day,
			ok: true, starts: daysAgo(1, 2, 3, 4, 5, 6, 7), conf: ConfidenceLow,
		},
		{
			name: "under 14 days: fallback, low (EC-10)", gran: GranularityDay, history: 13 * day,
			ok: true, starts: daysAgo(1, 2, 3, 4, 5, 6, 7), conf: ConfidenceLow,
		},
		{
			name: "3 days: fallback limited to the history", gran: GranularityHour, history: 3*day + time.Hour,
			ok: true, starts: daysAgo(1, 2, 3), conf: ConfidenceLow,
		},
		{
			// AC13: the 7-day-old window leaves the next same-slot baseline;
			// at 14 days it is back (EC-13).
			name: "hourly: 7-day-old exclusion left out, 14-day-old re-enters (AC13, EC-13)", gran: GranularityHour, history: 35 * day,
			excluded: excludeDaysAgo(7, 14, 21, 28),
			ok:       true, starts: daysAgo(14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "daily: 7-day-old exclusion left out, 14-day-old re-enters (AC13, EC-13)", gran: GranularityDay, history: 35 * day,
			excluded: excludeDaysAgo(7, 14),
			ok:       true, starts: daysAgo(14, 21, 28), conf: ConfidenceNormal,
		},
		{
			name: "excluding the 7-day-old sample of 3 drops to the fallback", gran: GranularityHour, history: 21 * day,
			excluded: excludeDaysAgo(7),
			ok:       true, starts: daysAgo(1, 2, 3, 4, 5, 6), conf: ConfidenceLow,
		},
		{
			name: "fallback samples are all excluded while flagged (EC-13)", gran: GranularityHour, history: 10 * day,
			excluded: excludeDaysAgo(2, 5, 7),
			ok:       true, starts: daysAgo(1, 3, 4, 6), conf: ConfidenceLow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, ok, err := SelectBaseline(BaselineInput{
				Granularity: tc.gran, Window: window, History: tc.history,
				Value: ageValue, Excluded: tc.excluded,
			})
			require.NoError(t, err)
			require.Equal(t, tc.ok, ok)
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
	_, _, err := SelectBaseline(BaselineInput{Granularity: "week", Value: ageValue, History: MaxHistory})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, _, err = SelectBaseline(BaselineInput{Granularity: GranularityHour, History: MaxHistory})
	require.ErrorIs(t, err, ErrInvalidInput)
}
