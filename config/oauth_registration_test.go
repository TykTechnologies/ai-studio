package config

import (
	"strings"
	"testing"
)

// OAUTH_REGISTRATION_POLICY is open when unset; an invalid value, or
// allowlist without hosts, refuses to start rather than falling back to open.
func TestOAuthRegistrationPolicy(t *testing.T) {
	load := func(policy, hosts string) *AppConf {
		vals := map[string]string{"OAUTH_REGISTRATION_POLICY": policy, "OAUTH_REGISTRATION_REDIRECT_HOSTS": hosts}
		return LoadFrom(func(k string) string { return vals[k] })
	}

	conf := load("", "")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if conf.OAuthRegistration.IsAllowlist() {
		t.Error("unset must be the open policy")
	}

	conf = load("allowlist", "app.example.com, cursor:")
	if err := conf.Err(); err != nil {
		t.Fatal(err)
	}
	if !conf.OAuthRegistration.IsAllowlist() {
		t.Error("allowlist not applied")
	}
	if err := conf.OAuthRegistration.Check([]string{"https://other.example.com/cb"}); err == nil {
		t.Error("allowlist accepted a host it does not list")
	}

	for _, bad := range [][2]string{{"closed", ""}, {"allowlist", ""}} {
		if err := load(bad[0], bad[1]).Err(); err == nil || !strings.Contains(err.Error(), "OAUTH_REGISTRATION_POLICY") {
			t.Errorf("%q/%q: error %v does not name OAUTH_REGISTRATION_POLICY", bad[0], bad[1], err)
		}
	}
}
