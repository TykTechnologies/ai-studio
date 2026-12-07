package netguard

import (
	"net/url"
	"strings"
	"testing"
)

// Validation errors reach logs and clients, so they never carry a URL's
// userinfo, query or fragment, where an endpoint can hold a key.
func TestValidationErrorsRedactURL(t *testing.T) {
	canaries := []string{"CANARY-USER", "CANARY-PW", "CANARY-KEY", "CANARY-FRAG"}
	check := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatal("want an error")
		}
		for _, c := range canaries {
			if strings.Contains(err.Error(), c) {
				t.Errorf("error %q contains %s", err, c)
			}
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}

	t.Run("upstream URL with no host", func(t *testing.T) {
		u, err := url.Parse("http://CANARY-USER:CANARY-PW@/v1/chat?key=CANARY-KEY#CANARY-FRAG")
		if err != nil {
			t.Fatal(err)
		}
		err = ValidateUpstreamURL(u)
		check(t, err, `upstream URL "http:///v1/chat" has no host`)
		if err := (Exemption{}).ValidateURL(u); err == nil || err.Error() != ValidateUpstreamURL(u).Error() {
			t.Errorf("Exemption.ValidateURL = %v, want the same redacted error", err)
		}
	})

	t.Run("opaque upstream URL (missing slashes)", func(t *testing.T) {
		u, err := url.Parse("http:CANARY-USER:CANARY-PW@host/v1?key=CANARY-KEY")
		if err != nil {
			t.Fatal(err)
		}
		check(t, ValidateUpstreamURL(u), `upstream URL "http:" has no host`)
	})

	for name, raw := range map[string]string{
		"bad host":   "http://CANARY-USER:CANARY-PW@exa mple.com/v1?key=CANARY-KEY#CANARY-FRAG",
		"bad port":   "http://user:CANARY-PW/v1",
		"bad escape": "http://host/CANARY-KEY%zz",
		"bad scheme": "1http://CANARY-USER:CANARY-PW@host/",
	} {
		t.Run("outbound policy, unparseable URL, "+name, func(t *testing.T) {
			_, err := NewURLPolicy(PolicyOptions{}).Validate(raw)
			check(t, err, "url is not valid")
		})
	}
}
