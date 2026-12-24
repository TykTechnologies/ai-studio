package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPerformanceConfig(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	assert.Equal(t, PerformanceConfig{RetentionDays: 35, MinTailSamples: 10, MinOutputTokens: 10},
		getPerformanceConfig(env(nil)), "defaults")

	assert.Equal(t, PerformanceConfig{RetentionDays: 7, MinTailSamples: 5, MinOutputTokens: 20},
		getPerformanceConfig(env(map[string]string{
			"PERFORMANCE_ROLLUP_RETENTION_DAYS": "7",
			"PERFORMANCE_MIN_TAIL_SAMPLES":      "5",
			"PERFORMANCE_MIN_OUTPUT_TOKENS":     "20",
		})))

	assert.Equal(t, PerformanceConfig{RetentionDays: 35, MinTailSamples: 10, MinOutputTokens: 10},
		getPerformanceConfig(env(map[string]string{
			"PERFORMANCE_ROLLUP_RETENTION_DAYS": "0",
			"PERFORMANCE_MIN_TAIL_SAMPLES":      "-3",
			"PERFORMANCE_MIN_OUTPUT_TOKENS":     "ten",
		})), "invalid values keep the defaults")
}
