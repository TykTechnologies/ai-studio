package config

import "strconv"

// SpendAnomaliesConfig switches spend anomaly detection (TAS-64,
// services/spendanomaly).
type SpendAnomaliesConfig struct {
	// Enabled is SPEND_ANOMALIES_ENABLED (default true), the hard switch:
	// off (false), nothing rolls up or evaluates, the routes answer 404 and the nav
	// entry is hidden. The administrator's on/off is the stored setting.
	Enabled bool
	// TestHarness is SPEND_ANOMALIES_TEST_HARNESS (default false): registers
	// the evaluate-at endpoint and stops the background scheduler, so runs
	// are deterministic. Never for production.
	TestHarness bool
	// Notifications is SPEND_ANOMALIES_NOTIFICATIONS (default true): false
	// stops the notification subscriber (events are still published).
	Notifications bool
}

func getSpendAnomaliesConfig(getenv func(string) string) SpendAnomaliesConfig {
	return SpendAnomaliesConfig{
		Enabled:       parseBoolEnv(getenv, "SPEND_ANOMALIES_ENABLED", true),
		TestHarness:   parseBoolEnv(getenv, "SPEND_ANOMALIES_TEST_HARNESS", false),
		Notifications: parseBoolEnv(getenv, "SPEND_ANOMALIES_NOTIFICATIONS", true),
	}
}

// parseBoolEnv reads a boolean variable, keeping def (with a warning) when
// it is unset or not a boolean.
func parseBoolEnv(getenv func(string) string, name string, def bool) bool {
	v := getenv(name)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		cfgLog.Warn().Msgf("Invalid %s value: %s. Using default: %t", name, v, def)
		return def
	}
	return b
}
