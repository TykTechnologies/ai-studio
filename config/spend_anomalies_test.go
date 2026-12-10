package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSpendAnomaliesConfig(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	assert.Equal(t, SpendAnomaliesConfig{Enabled: true, Notifications: true}, getSpendAnomaliesConfig(env(nil)),
		"on by default, notifications on")

	assert.Equal(t, SpendAnomaliesConfig{Notifications: true},
		getSpendAnomaliesConfig(env(map[string]string{"SPEND_ANOMALIES_ENABLED": "false"})),
		"false switches the feature off")

	assert.Equal(t, SpendAnomaliesConfig{Enabled: true, TestHarness: true, Notifications: false},
		getSpendAnomaliesConfig(env(map[string]string{
			"SPEND_ANOMALIES_ENABLED":       "true",
			"SPEND_ANOMALIES_TEST_HARNESS":  "1",
			"SPEND_ANOMALIES_NOTIFICATIONS": "false",
		})))

	assert.Equal(t, SpendAnomaliesConfig{Enabled: true, Notifications: true},
		getSpendAnomaliesConfig(env(map[string]string{"SPEND_ANOMALIES_ENABLED": "yes please"})),
		"an invalid value keeps the default")
}
