package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GATEWAY_ON_BEHALF_OF_HINT is ignore unless set, and a value that is
// neither ignore nor reject stops the start.
func TestOnBehalfOfHintMode(t *testing.T) {
	t.Setenv("ENCRYPTION_KEY", "12345678901234567890123456789012")
	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, "ignore", cfg.Gateway.OnBehalfOfHint)
	for in, want := range map[string]string{"": "ignore", "ignore": "ignore", "reject": "reject"} {
		t.Setenv("GATEWAY_ON_BEHALF_OF_HINT", in)
		cfg, err := Load("")
		require.NoError(t, err, in)
		assert.Equal(t, want, cfg.Gateway.OnBehalfOfHint)
	}
	for _, in := range []string{"Reject", "deny", "true"} {
		t.Setenv("GATEWAY_ON_BEHALF_OF_HINT", in)
		_, err := Load("")
		require.ErrorContains(t, err, "GATEWAY_ON_BEHALF_OF_HINT must be ignore or reject")
	}
}
