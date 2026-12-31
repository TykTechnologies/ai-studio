package config

import (
	"fmt"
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

	// The header (znqr.65) works without the TLS listener.
	t.Run("header", func(t *testing.T) {
		t.Setenv("SPIFFE_X509_ENABLED", "false")
		t.Setenv("TLS_ENABLED", "false")
		t.Setenv("SPIFFE_X509_HEADER", "X-Amzn-Mtls-Clientcert")
		_, err := Load("")
		assert.ErrorContains(t, err, "needs SPIFFE_X509_TRUSTED_PROXIES")
		for _, bad := range []string{"0.0.0.0/0", "::/0", "0.0.0.0/1", "128.0.0.0/1", "8000::/1", "10.0.0.0/7", "2000::/15", "lb.example.org", "10.0.0.0/33", "::ffff:10.0.0.0/104", "fe80::1%eth0"} {
			t.Setenv("SPIFFE_X509_TRUSTED_PROXIES", "10.1.0.0/16,"+bad)
			_, err = Load("")
			assert.ErrorContains(t, err, "SPIFFE_X509_TRUSTED_PROXIES", bad)
		}
		t.Setenv("SPIFFE_X509_TRUSTED_PROXIES", "10.1.2.3/16, 192.0.2.7, 2001:db8::/64")
		cfg, err := Load("")
		require.NoError(t, err)
		assert.Equal(t, SPIFFEX509HeaderPEM, cfg.Server.SPIFFEX509HeaderFormat, "the default")
		ranges, err := cfg.Server.TrustedProxyRanges()
		require.NoError(t, err)
		assert.Equal(t, "[10.1.0.0/16 192.0.2.7/32 2001:db8::/64]", fmt.Sprint(ranges))
		t.Setenv("SPIFFE_X509_TRUSTED_PROXIES", "10.0.0.0/8,fd00::/16")
		_, err = Load("")
		require.NoError(t, err, "the widest ranges")

		for _, own := range []string{"Authorization", "authorization", "X-Api-Key", "X-Goog-Api-Key", "Dummy-Authorization", "Cookie", "Host", "X-Forwarded-For",
			"Content-Length", "Transfer-Encoding", "x-tyk-project", "X-Tyk"} { // X-Tyk-Chain
			t.Setenv("SPIFFE_X509_HEADER", own)
			_, err = Load("")
			assert.ErrorContains(t, err, "the gateway itself uses", own)
		}
		t.Setenv("SPIFFE_X509_HEADER", "X-Amzn-Mtls-Clientcert")

		t.Setenv("SPIFFE_X509_HEADER_FORMAT", "xfcc")
		_, err = Load("")
		assert.ErrorContains(t, err, "use pem or rfc9440")
		t.Setenv("SPIFFE_X509_HEADER_FORMAT", "rfc9440")
		t.Setenv("SPIFFE_X509_HEADER", "Client Cert")
		_, err = Load("")
		assert.ErrorContains(t, err, "not a header name")
		t.Setenv("SPIFFE_X509_HEADER", "")
		_, err = Load("")
		assert.ErrorContains(t, err, "without SPIFFE_X509_HEADER")
		t.Setenv("SPIFFE_X509_HEADER", "Client-Cert")
		t.Setenv("GATEWAY_MODE", "standalone")
		_, err = Load("")
		assert.ErrorContains(t, err, "GATEWAY_MODE=edge")
	})

	t.Setenv("TLS_ENABLED", "false")
	_, err = Load("")
	assert.ErrorContains(t, err, "TLS_ENABLED=true")

	t.Setenv("TLS_ENABLED", "true")
	t.Setenv("GATEWAY_MODE", "standalone")
	_, err = Load("")
	assert.ErrorContains(t, err, "GATEWAY_MODE=edge")
}
