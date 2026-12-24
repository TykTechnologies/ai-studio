package config

import (
	"bytes"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An edge whose limit is below two heartbeats refuses valid tokens while the
// control plane is up: it says so at start, and starts with the value given.
func TestLoad_WarnsOfAShortCredentialSyncMaxAge(t *testing.T) {
	const msg = "is less than twice EDGE_HEARTBEAT_INTERVAL"
	for _, tc := range []struct {
		name, mode, maxAge, interval string
		warns                        bool
	}{
		{"below the interval", "edge", "20s", "30s", true},
		{"just below two intervals", "edge", "59s", "30s", true},
		{"two intervals", "edge", "60s", "30s", false},
		{"no limit", "edge", "0", "30s", false},
		{"long interval, default limit", "edge", "", "13h", true},
		{"defaults", "edge", "", "", false},
		{"not an edge", "standalone", "20s", "30s", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATEWAY_MODE", tc.mode)
			t.Setenv("CONTROL_ENDPOINT", "studio:50051")
			t.Setenv("EDGE_ID", "edge-1")
			t.Setenv("EDGE_AUTH_TOKEN", "test-token")
			t.Setenv("ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef")
			for k, v := range map[string]string{"EDGE_CREDENTIAL_SYNC_MAX_AGE": tc.maxAge, "EDGE_HEARTBEAT_INTERVAL": tc.interval} {
				if v != "" {
					t.Setenv(k, v)
				}
			}
			var logs bytes.Buffer
			saved := log.Logger
			log.Logger = zerolog.New(&logs)
			defer func() { log.Logger = saved }()

			cfg, err := Load("")
			require.NoError(t, err)
			if !tc.warns {
				assert.NotContains(t, logs.String(), msg)
				return
			}
			assert.Contains(t, logs.String(), `"level":"warn"`)
			assert.Contains(t, logs.String(), "EDGE_CREDENTIAL_SYNC_MAX_AGE ("+cfg.HubSpoke.CredentialSyncMaxAge.String()+") "+msg+" ("+cfg.HubSpoke.HeartbeatInterval.String()+")")
			if tc.maxAge != "" {
				assert.Equal(t, tc.maxAge, cfg.HubSpoke.CredentialSyncMaxAge.String(), "used as given")
			}
		})
	}
}
