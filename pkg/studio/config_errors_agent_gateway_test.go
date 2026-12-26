package studio

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
)

// An invalid AGENT_GATEWAY_URL refuses to start, and the error does not repeat
// it: it may hold a password (midsommar-clean-va1t).
func TestNewRefusesInvalidAgentGatewayURLFromEnv(t *testing.T) {
	opts := newTestOptions(t)
	vals := map[string]string{
		"DATABASE_TYPE":         "sqlite",
		"TELEMETRY_ENABLED":     "false",
		"MARKETPLACE_ENABLED":   "false",
		"DOCS_DISABLED":         "true",
		"TYK_AI_SECRET_KEY":     "embedded-test-secret-key",
		"BRANDING_STORAGE_PATH": t.TempDir(),
		"AGENT_GATEWAY_URL":     "http://user:hunter2@gateway:8080",
	}
	opts.Config = config.LoadFrom(func(k string) string { return vals[k] })

	s, err := New(opts)
	if s != nil {
		stopStudio(t, s)
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AGENT_GATEWAY_URL")
	assert.NotContains(t, err.Error(), "hunter2")
}
