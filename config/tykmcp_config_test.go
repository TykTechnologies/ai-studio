package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Activating a Tyk connection takes a second administrator unless the
// operator opts out (TAS-95).
func TestGetTykMCPConfig_RequireDifferentActivator(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR" {
				return v
			}
			return ""
		}
	}
	assert.True(t, getTykMCPConfig(env("")).RequireDifferentActivator, "default")
	assert.False(t, getTykMCPConfig(env("false")).RequireDifferentActivator, "false restores the single-admin flow")
	assert.True(t, getTykMCPConfig(env("true")).RequireDifferentActivator)
	assert.True(t, getTykMCPConfig(env("nope")).RequireDifferentActivator, "an invalid value keeps the default")
}
