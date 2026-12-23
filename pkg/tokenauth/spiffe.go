package tokenauth

import (
	"context"
	"crypto/x509"
	"strings"
)

// SPIFFE workload identity (identity contract R10, TAS-84 znqr.49): a
// JWT-SVID presented as a bearer token authenticates the workload its
// SPIFFE ID names, when a configured trust domain vouches for it. The
// SPIFFE ID becomes the verified actor, at the attested assurance level,
// and resolves to the Agent it is bound to (models.AppBindingSPIFFE). An
// X.509-SVID, a client certificate, proves the same SPIFFE ID (TAS-84
// znqr.65).

// Bundle sources of a trust domain (TrustDomain.BundleSource).
const (
	// BundleSourceStatic: the trust domain's bundle is configured as
	// written (a SPIFFE bundle, JWKS JSON).
	BundleSourceStatic = "static"
	// BundleSourceHTTPSWeb: the bundle is fetched from the trust domain's
	// SPIFFE bundle endpoint, authenticated with Web PKI (the system roots
	// and an optional CA bundle). Refreshed like an issuer's JWKS.
	BundleSourceHTTPSWeb = "https_web"
	// BundleSourceHTTPSSPIFFE is the bundle endpoint profile authenticated
	// by the endpoint's own X.509-SVID. Not supported: an edge could check
	// that only with a current bundle, which nobody keeps for it.
	BundleSourceHTTPSSPIFFE = "https_spiffe"
)

// BundleSources are the bundle sources a trust domain may use.
var BundleSources = []string{BundleSourceStatic, BundleSourceHTTPSWeb}

// TrustDomain is a SPIFFE trust domain as the edge receives it.
type TrustDomain struct {
	ID   uint
	Name string
	// TrustDomain is the trust domain name (example.org), the host of the
	// SPIFFE IDs it vouches for.
	TrustDomain string
	// Audiences: a JWT-SVID's aud must include one of them.
	Audiences []string
	// BundleSource is BundleSourceStatic or BundleSourceHTTPSWeb.
	BundleSource string
	// StaticBundle is the bundle (JWKS JSON) of a static source.
	StaticBundle string
	// BundleEndpointURL is the https bundle endpoint of an https_web
	// source; CABundle is PEM text trusted for it besides the system
	// roots.
	BundleEndpointURL string
	CABundle          string
	Enabled           bool
}

// CertificateValidator is a Validator that also authenticates X.509-SVIDs
// (contract R10, TAS-84 znqr.65).
type CertificateValidator interface {
	// ValidateCertificate authenticates a client certificate, leaf first,
	// then any intermediates, against the bundle of the enabled trust domain
	// its SPIFFE ID names. The caller has established that the client holds
	// the leaf's private key. A refusal is a *RefusalError marked SPIFFE.
	ValidateCertificate(ctx context.Context, chain []*x509.Certificate) (*Result, error)
}

// ClaimsSPIFFEID reports whether cert presents itself as an X.509-SVID: one
// of its URI SANs is a spiffe:// one. Any other client certificate says
// nothing about a workload here.
func ClaimsSPIFFEID(cert *x509.Certificate) bool {
	for _, u := range cert.URIs {
		if strings.EqualFold(u.Scheme, "spiffe") {
			return true
		}
	}
	return false
}

// spiffeIDMaxLen is the longest SPIFFE ID accepted (the SPIFFE ID
// specification's 2048 bytes).
const spiffeIDMaxLen = 2048

// ParseSPIFFEID returns the trust domain of a workload SPIFFE ID, checked
// against the SPIFFE ID specification on the raw string (no URL decoding):
// the lower-case scheme spiffe://, a trust domain name (ValidTrustDomainName:
// so no port or user info), and a non-empty path of "/"-separated segments,
// each non-empty, not "." or "..", of letters, digits, ".", "-" and "_" only
// (so no percent-encoding, query, fragment, or trailing slash). At most
// 2048 bytes. ok is false for anything else. Agent bindings
// (models.AppBindingSPIFFE) are checked with it too.
func ParseSPIFFEID(id string) (trustDomain string, ok bool) {
	rest, found := strings.CutPrefix(id, "spiffe://")
	if !found || len(id) > spiffeIDMaxLen {
		return "", false
	}
	td, path, found := strings.Cut(rest, "/")
	if !found || !ValidTrustDomainName(td) {
		return "", false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
				return "", false
			}
		}
	}
	return td, true
}

// ValidTrustDomainName reports whether name is a trust domain name: lower
// case letters, digits, dots, dashes and underscores (the SPIFFE ID
// specification), not empty.
func ValidTrustDomainName(name string) bool {
	if name == "" || len(name) > 255 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
