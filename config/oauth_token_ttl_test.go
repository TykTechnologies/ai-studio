package config

import (
	"strings"
	"testing"
	"time"
)

// The MCP OAuth token lifetimes default to 1h and 720h, and a coding tool's
// sign-in to 720h; an invalid or non-positive value refuses to start.
func TestOAuthTokenTTLs(t *testing.T) {
	load := func(access, refresh, signIn string) *AppConf {
		vals := map[string]string{"OAUTH_ACCESS_TOKEN_TTL": access, "OAUTH_REFRESH_TOKEN_TTL": refresh, "OAUTH_SIGN_IN_MAX_LIFETIME": signIn}
		return LoadFrom(func(k string) string { return vals[k] })
	}

	conf := load("", "", "")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if conf.OAuthAccessTokenTTL != time.Hour || conf.OAuthRefreshTokenTTL != 720*time.Hour || conf.OAuthSignInMaxLifetime != 720*time.Hour {
		t.Errorf("defaults: got %s, %s and %s", conf.OAuthAccessTokenTTL, conf.OAuthRefreshTokenTTL, conf.OAuthSignInMaxLifetime)
	}

	conf = load("15m", "24h", "168h")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if conf.OAuthAccessTokenTTL != 15*time.Minute || conf.OAuthRefreshTokenTTL != 24*time.Hour || conf.OAuthSignInMaxLifetime != 168*time.Hour {
		t.Errorf("set: got %s, %s and %s", conf.OAuthAccessTokenTTL, conf.OAuthRefreshTokenTTL, conf.OAuthSignInMaxLifetime)
	}

	for _, bad := range []string{"soon", "0", "-1h"} {
		if err := load(bad, "", "").Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_ACCESS_TOKEN_TTL") {
			t.Errorf("access %q: error %v", bad, err)
		}
		if err := load("", bad, "").Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_REFRESH_TOKEN_TTL") {
			t.Errorf("refresh %q: error %v", bad, err)
		}
		if err := load("", "", bad).Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_SIGN_IN_MAX_LIFETIME") {
			t.Errorf("sign-in %q: error %v", bad, err)
		}
	}
}
