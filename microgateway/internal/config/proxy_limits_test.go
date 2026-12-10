package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_ProxyRequestLimits(t *testing.T) {
	t.Setenv("ENCRYPTION_KEY", "12345678901234567890123456789012")
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Zero(t, cfg.Gateway.MaxRequestBodyBytes, "0 keeps the gateway's default (64 MiB)")
	assert.Empty(t, cfg.Gateway.StripClientHeaders)

	t.Setenv("PROXY_MAX_REQUEST_BODY_BYTES", "1048576")
	t.Setenv("PROXY_STRIP_CLIENT_HEADERS", "X-Tenant-Secret,x-internal-*")
	cfg, err = Load("")
	require.NoError(t, err)
	assert.Equal(t, int64(1048576), cfg.Gateway.MaxRequestBodyBytes)
	assert.Equal(t, []string{"X-Tenant-Secret", "x-internal-*"}, cfg.Gateway.StripClientHeaders)
}
