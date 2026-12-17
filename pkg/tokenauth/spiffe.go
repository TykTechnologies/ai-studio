package tokenauth

import (
	"net/url"
	"strings"
)

// SPIFFE workload identity (identity contract R10, TAS-84 znqr.49): a
// JWT-SVID presented as a bearer token authenticates the workload its
// SPIFFE ID names, when a configured trust domain vouches for it. The
// SPIFFE ID becomes the verified actor, at the attested assurance level,
// and resolves to the Agent it is bound to (models.AppBindingSPIFFE).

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
	// by the endpoint's own X.509-SVID. Not supported yet: it comes with
	// X.509-SVID support (midsommar-clean-znqr.65).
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

// ParseSPIFFEID returns the trust domain of a SPIFFE ID
// (spiffe://trust-domain/path): lower-case scheme and trust domain, a
// non-empty path, no port, user info, query or fragment. ok is false for
// anything else.
func ParseSPIFFEID(id string) (trustDomain string, ok bool) {
	if !strings.HasPrefix(id, "spiffe://") {
		return "", false
	}
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "spiffe" || u.Host == "" || u.User != nil || u.Port() != "" ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Path == "" || u.Path == "/" ||
		strings.HasSuffix(u.Path, "/") || u.Host != strings.ToLower(u.Host) {
		return "", false
	}
	return u.Host, true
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
