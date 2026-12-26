package config

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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

// A config from before 2.4 may still set GATEWAY_MAX_REQUEST_SIZE: the gateway
// starts, and says once which setting limits a request body.
func TestLoad_MaxRequestSizeWarning(t *testing.T) {
	const old, limit = "GATEWAY_MAX_REQUEST_SIZE", "PROXY_MAX_REQUEST_BODY_BYTES"
	for name, tc := range map[string]struct {
		old, limit string
		want       string // the limit the warning names; "" for no warning
	}{
		"not set":                   {"", "", ""},
		"not set, limit set":        {"", "1048576", ""},
		"as shipped":                {"10485760", "", "67108864 bytes"},
		"with the working limit":    {"10485760", "1048576", " 1048576 bytes"},
		"limit 0 is the default":    {"10485760", "0", "67108864 bytes"},
		"a value that is no number": {"10MB", "", "67108864 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENCRYPTION_KEY", "12345678901234567890123456789012")
			t.Setenv(old, tc.old)
			t.Setenv(limit, tc.limit)
			var logs bytes.Buffer
			saved := log.Logger
			log.Logger = zerolog.New(&logs)
			defer func() { log.Logger = saved }()

			_, err := Load("")
			require.NoError(t, err)
			if tc.want == "" {
				assert.NotContains(t, logs.String(), old)
				return
			}
			assert.Equal(t, 1, strings.Count(logs.String(), old), "one warning")
			assert.Contains(t, logs.String(), limit)
			assert.Contains(t, logs.String(), tc.want)
		})
	}
}
