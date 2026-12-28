// tests/helm_stream_limits_test.go
//
// The microgateway chart's limits for streamed calls (TAS-137). The renders
// skip when helm is missing.
package tests

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHelmStreamLimitDefaults(t *testing.T) {
	data := edgeConfig(t, helmTemplate(t))
	assert.Equal(t, "300s", data["GATEWAY_TIMEOUT"])
	assert.Equal(t, "5m", data["GATEWAY_STREAM_IDLE_TIMEOUT"])
	assert.Equal(t, "30m", data["GATEWAY_STREAM_MAX_DURATION"])
}

func TestHelmStreamLimitOverrides(t *testing.T) {
	data := edgeConfig(t, helmTemplate(t,
		"--set", "microgateway.config.gatewayStreamIdleTimeout=90s",
		"--set", "microgateway.config.gatewayStreamMaxDuration=1h",
	))
	assert.Equal(t, "90s", data["GATEWAY_STREAM_IDLE_TIMEOUT"])
	assert.Equal(t, "1h", data["GATEWAY_STREAM_MAX_DURATION"])
}

// An upgrade with --reuse-values renders without the new values: the
// settings are left out and the edge's own defaults apply.
func TestHelmStreamLimitsLeftOutWhenUnset(t *testing.T) {
	unset := filepath.Join(t.TempDir(), "unset.yaml")
	require.NoError(t, os.WriteFile(unset, []byte(
		"microgateway:\n  config:\n    gatewayStreamIdleTimeout: null\n    gatewayStreamMaxDuration: null\n"), 0o600))
	data := edgeConfig(t, helmTemplate(t, "-f", unset))
	assert.NotContains(t, data, "GATEWAY_STREAM_IDLE_TIMEOUT")
	assert.NotContains(t, data, "GATEWAY_STREAM_MAX_DURATION")
	assert.Contains(t, data, "GATEWAY_TIMEOUT")
}
