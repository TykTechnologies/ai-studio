package tokenauth

import (
	"strings"
	"testing"
)

func TestParseSPIFFEID(t *testing.T) {
	for id, want := range map[string]string{
		"spiffe://example.org/ns/prod/sa/bot": "example.org",
		"spiffe://a-b_c.d/x":                  "a-b_c.d",
	} {
		td, ok := ParseSPIFFEID(id)
		if !ok || td != want {
			t.Errorf("ParseSPIFFEID(%q) = %q, %v; want %q", id, td, ok, want)
		}
	}
	for _, id := range []string{
		"", "example.org/x", "https://example.org/x", "spiffe://example.org", "spiffe://example.org/",
		"spiffe://example.org/x/", "spiffe://Example.org/x", "spiffe://example.org:443/x", "spiffe://u@example.org/x",
		"spiffe://example.org/x?q=1", "spiffe://example.org/x#f", "spiffe:///x", "SPIFFE://example.org/x",
	} {
		if td, ok := ParseSPIFFEID(id); ok {
			t.Errorf("ParseSPIFFEID(%q) accepted (%q)", id, td)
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
