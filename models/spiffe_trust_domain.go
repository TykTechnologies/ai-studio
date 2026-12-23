package models

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SPIFFETrustDomain is a SPIFFE trust domain whose SVIDs Microgateways
// accept (identity contract R10, TAS-84 znqr.49; Enterprise). A JWT-SVID
// whose SPIFFE ID is in the trust domain, signed with a key of its bundle
// and carrying one of its audiences, authenticates the Agent the SPIFFE ID
// is bound to (AppBindingSPIFFE) at the attested assurance level; so does an
// X.509-SVID issued by a CA of its bundle, on a Microgateway that asks for
// client certificates (TAS-84 znqr.65; audiences do not apply). An endpoint
// with token authentication on accepts every enabled trust domain when it
// names no issuers, and none when it does. A bundle endpoint is fetched by each edge, refreshed and kept when
// unreachable as issuers' JWKS are (TokenAuthSettings JWKS cache TTL and
// max staleness); a bundle's spiffe_refresh_hint shortens the TTL, down
// to 5 minutes.
type SPIFFETrustDomain struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Name string `json:"name" gorm:"size:255;not null"`
	// TrustDomain is the trust domain name (example.org), unique.
	TrustDomain string `json:"trust_domain" gorm:"size:255;not null;uniqueIndex"`
	// Audiences: a JWT-SVID's aud must include one of them.
	Audiences []string `json:"audiences" gorm:"serializer:json"`
	// BundleSource is static or https_web (tokenauth.BundleSources).
	BundleSource string `json:"bundle_source" gorm:"size:16;not null;default:'static'"`
	// StaticBundle is the SPIFFE bundle (JWKS JSON) of a static source.
	StaticBundle string `json:"static_bundle" gorm:"type:text"`
	// BundleEndpointURL is the https SPIFFE bundle endpoint of an
	// https_web source; CABundle optional PEM certificates trusted for it.
	BundleEndpointURL string `json:"bundle_endpoint_url" gorm:"type:text"`
	CABundle          string `json:"ca_bundle" gorm:"type:text"`

	Enabled bool `json:"enabled" gorm:"not null;default:false"`
}

// TableName is the table's name.
func (SPIFFETrustDomain) TableName() string { return "spiffe_trust_domains" }

// Normalize trims the fields, drops blank and repeated audiences, and
// defaults the bundle source to static.
func (d *SPIFFETrustDomain) Normalize() {
	d.Name = strings.TrimSpace(d.Name)
	d.TrustDomain = strings.TrimSpace(d.TrustDomain)
	d.BundleSource = strings.TrimSpace(d.BundleSource)
	if d.BundleSource == "" {
		d.BundleSource = tokenauth.BundleSourceStatic
	}
	d.BundleEndpointURL = strings.TrimSpace(d.BundleEndpointURL)
	var auds []string
	for _, a := range d.Audiences {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(auds, a) {
			auds = append(auds, a)
		}
	}
	d.Audiences = auds
}

// Validate checks the trust domain as written (after Normalize): a name; a
// trust domain name (lower case, no scheme or path); at least one
// audience; a known bundle source with its fields: a static bundle with at
// least one JWT-SVID key or X.509-SVID CA, or an https bundle endpoint and a CA bundle of
// PEM certificates, if any.
func (d *SPIFFETrustDomain) Validate() error {
	if d.Name == "" {
		return errors.New("name is required")
	}
	if !tokenauth.ValidTrustDomainName(d.TrustDomain) {
		return errors.New("trust domain must be a trust domain name such as example.org: lower case letters, digits, dots, dashes and underscores, without spiffe:// or a path")
	}
	if len(d.Audiences) == 0 {
		return errors.New("at least one audience is required")
	}
	// A bundle is stored and shown whatever the source, so it is checked
	// even when the source does not use it.
	if d.BundleSource == tokenauth.BundleSourceStatic || strings.TrimSpace(d.StaticBundle) != "" {
		if err := ValidateSPIFFEBundle(d.StaticBundle); err != nil {
			return fmt.Errorf("static bundle: %w", err)
		}
	}
	switch d.BundleSource {
	case tokenauth.BundleSourceStatic:
	case tokenauth.BundleSourceHTTPSWeb:
		if err := ValidateTokenIssuerURL(d.BundleEndpointURL); err != nil {
			return fmt.Errorf("bundle endpoint URL %w", err)
		}
		if strings.TrimSpace(d.CABundle) != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(d.CABundle)) {
			return errors.New("CA bundle holds no PEM certificate")
		}
	case tokenauth.BundleSourceHTTPSSPIFFE:
		return errors.New("bundle source https_spiffe (a bundle endpoint authenticated by its own X.509-SVID) is not supported: use https_web, with the CA of the endpoint's own certificate in ca_bundle if it is a private one, or a static bundle")
	default:
		return fmt.Errorf("bundle source must be one of %s", strings.Join(tokenauth.BundleSources, ", "))
	}
	return nil
}

// ValidateSPIFFEBundle checks that bundle is a SPIFFE bundle (a JWKS
// document) holding at least one JWT-SVID signing key (use jwt-svid, kty RSA
// or EC, and a kid) or X.509-SVID CA (use x509-svid, and one CA certificate in
// x5c). The keys themselves are checked by the edge's
// validator. A bundle with a private or symmetric key anywhere in it is
// refused (jwkPrivateMember); no error repeats a value of the bundle.
func ValidateSPIFFEBundle(bundle string) error {
	if m := jwkPrivateMember(bundle); m != "" {
		return fmt.Errorf("holds a private or symmetric key (member %q); it was not saved, but treat that key as exposed and replace it: a bundle holds public keys only", m)
	}
	var doc struct {
		Keys []struct {
			Kty string   `json:"kty"`
			Use string   `json:"use"`
			Kid string   `json:"kid"`
			X5C []string `json:"x5c"`
		} `json:"keys"`
	}
	if err := json.Unmarshal([]byte(bundle), &doc); err != nil {
		return errors.New("must be a SPIFFE bundle (JWKS JSON)")
	}
	for _, k := range doc.Keys {
		if k.Use == "jwt-svid" && (k.Kty == "RSA" || k.Kty == "EC") && k.Kid != "" {
			return nil
		}
		if k.Use == "x509-svid" && len(k.X5C) == 1 && isCACertificate(k.X5C[0]) {
			return nil
		}
	}
	return errors.New("holds no JWT-SVID key (use jwt-svid, kty RSA or EC, with a kid) and no X.509-SVID CA (use x509-svid, with one CA certificate in x5c)")
}

// isCACertificate reports whether s is a CA certificate, base64 DER.
func isCACertificate(s string) bool {
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return false
	}
	cert, err := x509.ParseCertificate(der)
	return err == nil && cert.BasicConstraintsValid && cert.IsCA
}

// jwkPrivateMembers are the JWK members that hold key material which is not
// public: those of RSA, EC and OKP private keys (RFC 7518 6.2.2 and 6.3.2,
// RFC 8037) and k, a symmetric key.
var jwkPrivateMembers = []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"}

// jwkPrivateMember returns the first of jwkPrivateMembers in doc, a JWKS
// document, or "". It looks at every object of the document, in keys nobody
// uses and in repeated members too, because the text is stored as written;
// and it ignores case, as Go's JSON decoding does. It stops where doc is no
// longer JSON.
func jwkPrivateMember(doc string) string {
	dec := json.NewDecoder(strings.NewReader(doc))
	// One entry per open object or array; name: the next string is a
	// member's name.
	type level struct{ object, name bool }
	var open []level
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if len(open) > 0 && open[len(open)-1].name {
			if s, ok := tok.(string); ok {
				if i := slices.IndexFunc(jwkPrivateMembers, func(m string) bool { return strings.EqualFold(m, s) }); i >= 0 {
					return jwkPrivateMembers[i]
				}
				open[len(open)-1].name = false
				continue
			}
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			open = append(open, level{object: tok == json.Delim('{'), name: tok == json.Delim('{')})
			continue
		case json.Delim('}'), json.Delim(']'):
			open = open[:len(open)-1]
		}
		// A value ended: in an object a name comes next.
		if n := len(open); n > 0 {
			open[n-1].name = open[n-1].object
		}
	}
}

// ListSPIFFETrustDomains returns every trust domain, by name.
func ListSPIFFETrustDomains(db *gorm.DB) ([]SPIFFETrustDomain, error) {
	var out []SPIFFETrustDomain
	err := db.Order("name, id").Find(&out).Error
	return out, err
}
