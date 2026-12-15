package config

import "strconv"

// PerformanceConfig tunes LLM performance analytics (TAS-135,
// services/performance).
type PerformanceConfig struct {
	// RetentionDays is PERFORMANCE_ROLLUP_RETENTION_DAYS (default 35): how
	// long hourly performance rollups are kept, and how far back the
	// performance API and its date picker reach.
	RetentionDays int
	// MinTailSamples is PERFORMANCE_MIN_TAIL_SAMPLES (default 10): a
	// percentile p is shown only with at least MinTailSamples ÷ (1 − p)
	// samples (p50 20, p90 100, p95 200, p99 1,000).
	MinTailSamples int
	// MinOutputTokens is PERFORMANCE_MIN_OUTPUT_TOKENS (default 10):
	// requests with fewer output tokens are left out of output speed.
	MinOutputTokens int
}

// Performance analytics defaults.
const (
	DefaultPerformanceRetentionDays   = 35
	DefaultPerformanceMinTailSamples  = 10
	DefaultPerformanceMinOutputTokens = 10
)

func getPerformanceConfig(getenv func(string) string) PerformanceConfig {
	return PerformanceConfig{
		RetentionDays:   parsePositiveIntEnv(getenv, "PERFORMANCE_ROLLUP_RETENTION_DAYS", DefaultPerformanceRetentionDays),
		MinTailSamples:  parsePositiveIntEnv(getenv, "PERFORMANCE_MIN_TAIL_SAMPLES", DefaultPerformanceMinTailSamples),
		MinOutputTokens: parsePositiveIntEnv(getenv, "PERFORMANCE_MIN_OUTPUT_TOKENS", DefaultPerformanceMinOutputTokens),
	}
}

// parsePositiveIntEnv reads a positive integer, keeping def (with a
// warning) when it is unset, not a number, or below 1.
func parsePositiveIntEnv(getenv func(string) string, name string, def int) int {
	v := getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		cfgLog.Warn().Msgf("Invalid %s value: %s. Using default: %d", name, v, def)
		return def
	}
	return n
}
