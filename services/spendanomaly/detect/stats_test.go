package detect

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMedianAndMAD(t *testing.T) {
	cases := []struct {
		name   string
		in     []float64
		median float64
		mad    float64
	}{
		{"empty", nil, 0, 0},
		{"single", []float64{7}, 7, 0},
		{"odd unsorted", []float64{9, 1, 5}, 5, 4},
		{"even", []float64{4, 1, 3, 2}, 2.5, 1},
		{"all equal gives MAD 0", []float64{3, 3, 3, 3}, 3, 0},
		{"all zero", []float64{0, 0, 0}, 0, 0},
		{"outlier robust", []float64{10, 11, 9, 10, 1000}, 10, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]float64(nil), tc.in...)
			assert.Equal(t, tc.median, Median(tc.in))
			assert.Equal(t, tc.mad, MAD(tc.in))
			assert.Equal(t, in, append([]float64(nil), tc.in...), "input must not be modified")
		})
	}
}

func TestFinite(t *testing.T) {
	assert.True(t, finite())
	assert.True(t, finite(0, -1, 1e300))
	assert.False(t, finite(1, math.NaN()))
	assert.False(t, finite(math.Inf(1)))
	assert.False(t, finite(math.Inf(-1)))
}
