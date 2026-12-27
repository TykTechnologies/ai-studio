package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamLimits(t *testing.T) {
	const idle, longest = "GATEWAY_STREAM_IDLE_TIMEOUT", "GATEWAY_STREAM_MAX_DURATION"
	t.Setenv("ENCRYPTION_KEY", "12345678901234567890123456789012")
	for name, tc := range map[string]struct {
		env     map[string]string
		wantErr []string
		idle    time.Duration
		max     time.Duration
	}{
		"defaults":           {nil, nil, 5 * time.Minute, 30 * time.Minute},
		"both set":           {map[string]string{idle: "90s", longest: "2h"}, nil, 90 * time.Second, 2 * time.Hour},
		"equal":              {map[string]string{idle: "10m", longest: "10m"}, nil, 10 * time.Minute, 10 * time.Minute},
		"idle zero":          {map[string]string{idle: "0"}, []string{idle, "more than 0"}, 0, 0},
		"idle negative":      {map[string]string{idle: "-1s"}, []string{idle, "more than 0"}, 0, 0},
		"idle unreadable":    {map[string]string{idle: "five minutes"}, []string{idle}, 0, 0},
		"idle without unit":  {map[string]string{idle: "300"}, []string{idle}, 0, 0},
		"longest zero":       {map[string]string{longest: "0s"}, []string{longest, "more than 0"}, 0, 0},
		"longest negative":   {map[string]string{longest: "-5m"}, []string{longest, "more than 0"}, 0, 0},
		"longest unreadable": {map[string]string{longest: "soon"}, []string{longest}, 0, 0},
		"idle above longest": {map[string]string{idle: "31m"}, []string{idle, longest, "must not be more than"}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := Load("")
			if tc.wantErr != nil {
				require.Error(t, err)
				for _, want := range tc.wantErr {
					assert.ErrorContains(t, err, want)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.idle, cfg.Gateway.StreamIdleTimeout)
			assert.Equal(t, tc.max, cfg.Gateway.StreamMaxDuration)
		})
	}
}
