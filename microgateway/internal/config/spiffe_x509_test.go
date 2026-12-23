package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SPIFFE_X509_ENABLED is off by default and needs a hub-managed Microgateway
// that serves TLS itself (TAS-84 znqr.65).
func TestLoad_SPIFFEX509(t *testing.T) {
	for k, v := range map[string]string{
		"ENCRYPTION_KEY": "12345678901234567890123456789012",
		"GATEWAY_MODE":   "edge", "CONTROL_ENDPOINT": "hub:50051", "EDGE_ID": "edge-1", "EDGE_AUTH_TOKEN": "token",
		"TLS_ENABLED": "true", "TLS_CERT_PATH": "cert.pem", "TLS_KEY_PATH": "key.pem",
	} {
		t.Setenv(k, v)
	}
	cfg, err := Load("")
	require.NoError(t, err)
	assert.False(t, cfg.Server.SPIFFEX509Enabled)

	t.Setenv("SPIFFE_X509_ENABLED", "true")
	cfg, err = Load("")
	require.NoError(t, err)
	assert.True(t, cfg.Server.SPIFFEX509Enabled)

	t.Setenv("TLS_ENABLED", "false")
	_, err = Load("")
	assert.ErrorContains(t, err, "TLS_ENABLED=true")

	t.Setenv("TLS_ENABLED", "true")
	t.Setenv("GATEWAY_MODE", "standalone")
	_, err = Load("")
	assert.ErrorContains(t, err, "GATEWAY_MODE=edge")
}
