package detect

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifyDriver(t *testing.T) {
	base := []Usage{
		{Requests: 100, Tokens: 100_000, Cost: usd(1)},
		{Requests: 110, Tokens: 110_000, Cost: usd(1.1)},
		{Requests: 90, Tokens: 90_000, Cost: usd(0.9)},
	}
	cases := []struct {
		name     string
		window   Usage
		baseline []Usage
		want     Driver
	}{
		{
			// AC2: same traffic, switched to a 5x pricier model.
			name: "mix: cost per token rose (AC2)", window: Usage{Requests: 100, Tokens: 100_000, Cost: usd(5)},
			baseline: base, want: DriverMix,
		},
		{
			// AC3: a looping agent sends 5x the requests.
			name: "volume: requests rose (AC3)", window: Usage{Requests: 500, Tokens: 500_000, Cost: usd(5)},
			baseline: base, want: DriverVolume,
		},
		{
			// EC-6: a few very large requests.
			name: "size: tokens per request rose (EC-6)", window: Usage{Requests: 100, Tokens: 800_000, Cost: usd(8)},
			baseline: base, want: DriverSize,
		},
		{
			name: "unpriced: zero cost skips mix", window: Usage{Requests: 300, Tokens: 300_000},
			baseline: []Usage{{Requests: 100, Tokens: 100_000}}, want: DriverVolume,
		},
		{name: "no baseline: unknown", window: Usage{Requests: 5, Tokens: 5, Cost: 5}, want: DriverUnknown},
		{name: "nothing rose: unknown", window: Usage{Requests: 50, Tokens: 50_000, Cost: usd(0.5)}, baseline: base, want: DriverUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ClassifyDriver(tc.window, tc.baseline))
		})
	}
}
