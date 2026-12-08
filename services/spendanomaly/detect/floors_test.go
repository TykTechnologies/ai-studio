package detect

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ptr(v float64) *float64 { return &v }

func TestCostFloors(t *testing.T) {
	cases := []struct {
		name          string
		hourly, daily []float64
		override      *FloorOverride
		wantH, wantD  float64
		wantSource    FloorSource
	}{
		{"zero org (no rollups)", nil, nil, nil, usd(1), usd(5), FloorSourceScaled},
		{"tiny org", repeat(usd(0.01), 168), repeat(usd(0.24), 7), nil, usd(1), usd(5), FloorSourceScaled},
		{"$50/day org: hourly $1", repeat(usd(50.0/24), 168), repeat(usd(50), 7), nil, usd(1), usd(5), FloorSourceScaled},
		{"$50k/day org: hourly ~$104", repeat(usd(50000.0/24), 168), repeat(usd(50000), 7), nil, usd(104.1666667), usd(2500), FloorSourceScaled},
		{
			"override replaces both", repeat(usd(50000.0/24), 168), repeat(usd(50000), 7),
			&FloorOverride{Hourly: ptr(usd(20)), Daily: ptr(usd(300))}, usd(20), usd(300), FloorSourceOverride,
		},
		{
			"hourly-only override keeps the scaled daily", repeat(usd(50000.0/24), 168), repeat(usd(50000), 7),
			&FloorOverride{Hourly: ptr(usd(20))}, usd(20), usd(2500), FloorSourceOverride,
		},
		{
			"daily-only override", nil, nil,
			&FloorOverride{Daily: ptr(usd(7))}, usd(1), usd(7), FloorSourceOverride,
		},
		{
			"cleared override restores the scaled floor (EC-38)", repeat(usd(50000.0/24), 168), repeat(usd(50000), 7),
			&FloorOverride{}, usd(104.1666667), usd(2500), FloorSourceScaled,
		},
		{
			"non-positive override is ignored", nil, nil,
			&FloorOverride{Hourly: ptr(0), Daily: ptr(-1)}, usd(1), usd(5), FloorSourceScaled,
		},
		{
			"non-finite override is ignored", nil, nil,
			&FloorOverride{Hourly: ptr(math.Inf(1)), Daily: ptr(math.NaN())}, usd(1), usd(5), FloorSourceScaled,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := CostFloors(tc.hourly, tc.daily, tc.override)
			assert.InDelta(t, tc.wantH, f.Hourly, 0.01)
			assert.InDelta(t, tc.wantD, f.Daily, 0.01)
			assert.Equal(t, tc.wantSource, f.Source)
		})
	}
}

func TestUnpricedFloors(t *testing.T) {
	f, err := UnpricedFloors(MetricRequests)
	require.NoError(t, err)
	assert.Equal(t, Floors{Hourly: 50, Daily: 1200, Source: FloorSourceScaled}, f)

	f, err = UnpricedFloors(MetricTokens)
	require.NoError(t, err)
	assert.Equal(t, Floors{Hourly: 50000, Daily: 1200000, Source: FloorSourceScaled}, f)

	_, err = UnpricedFloors(MetricCost)
	require.ErrorIs(t, err, ErrInvalidInput)
}

func TestUnpriced(t *testing.T) {
	assert.True(t, Unpriced(0, nil))
	assert.True(t, Unpriced(0, []float64{0, 0}))
	assert.False(t, Unpriced(1, []float64{0}))
	assert.False(t, Unpriced(0, []float64{0, 3}))
}

func TestFloorsFor(t *testing.T) {
	f := Floors{Hourly: 1, Daily: 5}
	h, err := f.For(GranularityHour)
	require.NoError(t, err)
	assert.Equal(t, 1.0, h)
	d, err := f.For(GranularityDay)
	require.NoError(t, err)
	assert.Equal(t, 5.0, d)
	_, err = f.For("week")
	require.ErrorIs(t, err, ErrInvalidInput)
}
