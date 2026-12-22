package tokenauth

import (
	"strings"
	"testing"
)

// TAS-84 znqr.201: the SPIFFE ID specification, on the raw string.
func TestParseSPIFFEID(t *testing.T) {
	for id, want := range map[string]string{
		"spiffe://example.org/ns/prod/sa/bot":  "example.org",
		"spiffe://a-b_c.d/x":                   "a-b_c.d",
		"spiffe://example.org/Upper.Case-ok_1": "example.org",
		"spiffe://example.org/a/...":           "example.org",
		"spiffe://example.org/" + strings.Repeat("a", 2048-len("spiffe://example.org/")): "example.org",
	} {
		td, ok := ParseSPIFFEID(id)
		if !ok || td != want {
			t.Errorf("ParseSPIFFEID(%q) = %q, %v; want %q", id, td, ok, want)
		}
	}
	for name, id := range map[string]string{
		"empty":                   "",
		"no scheme":               "example.org/x",
		"other scheme":            "https://example.org/x",
		"upper-case scheme":       "SPIFFE://example.org/x",
		"no path":                 "spiffe://example.org",
		"root path":               "spiffe://example.org/",
		"trailing slash":          "spiffe://example.org/x/",
		"empty segment":           "spiffe://example.org/a//b",
		"dot segment":             "spiffe://example.org/a/./b",
		"dot-dot segment":         "spiffe://example.org/../x",
		"dot-dot last":            "spiffe://example.org/a/..",
		"percent-encoding":        "spiffe://example.org/a%2Fb",
		"space":                   "spiffe://example.org/a b",
		"bare query":              "spiffe://example.org/x?",
		"query":                   "spiffe://example.org/x?q=1",
		"fragment":                "spiffe://example.org/x#f",
		"bare fragment":           "spiffe://example.org/x#",
		"other character":         "spiffe://example.org/a:b",
		"non-ASCII":               "spiffe://example.org/caf\u00e9",
		"upper-case trust domain": "spiffe://Example.org/x",
		"port":                    "spiffe://example.org:443/x",
		"user info":               "spiffe://u@example.org/x",
		"empty trust domain":      "spiffe:///x",
		"too long":                "spiffe://example.org/" + strings.Repeat("a", 2048),
	} {
		if td, ok := ParseSPIFFEID(id); ok {
			t.Errorf("%s: ParseSPIFFEID(%q) accepted (%q)", name, id, td)
		}
	}
}

func TestValidTrustDomainName(t *testing.T) {
	for _, ok := range []string{"example.org", "prod", "a-b_c.9"} {
		if !ValidTrustDomainName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "Example.org", "spiffe://example.org", "example.org/x", "example.org:443", strings.Repeat("a", 256)} {
		if ValidTrustDomainName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
