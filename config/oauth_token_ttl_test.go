package config

import (
	"strings"
	"testing"
	"time"
)

// The MCP OAuth token lifetimes default to 1h and 720h; an invalid or
// non-positive value refuses to start.
func TestOAuthTokenTTLs(t *testing.T) {
	load := func(access, refresh string) *AppConf {
		vals := map[string]string{"OAUTH_ACCESS_TOKEN_TTL": access, "OAUTH_REFRESH_TOKEN_TTL": refresh}
		return LoadFrom(func(k string) string { return vals[k] })
	}

	conf := load("", "")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if conf.OAuthAccessTokenTTL != time.Hour || conf.OAuthRefreshTokenTTL != 720*time.Hour {
		t.Errorf("defaults: got %s and %s", conf.OAuthAccessTokenTTL, conf.OAuthRefreshTokenTTL)
	}

	conf = load("15m", "24h")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if conf.OAuthAccessTokenTTL != 15*time.Minute || conf.OAuthRefreshTokenTTL != 24*time.Hour {
		t.Errorf("set: got %s and %s", conf.OAuthAccessTokenTTL, conf.OAuthRefreshTokenTTL)
	}

	for _, bad := range []string{"soon", "0", "-1h"} {
		if err := load(bad, "").Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_ACCESS_TOKEN_TTL") {
			t.Errorf("access %q: error %v", bad, err)
		}
		if err := load("", bad).Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_REFRESH_TOKEN_TTL") {
			t.Errorf("refresh %q: error %v", bad, err)
		}
	}
}
