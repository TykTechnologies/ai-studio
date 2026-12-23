package models_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"math/big"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSPIFFEBundle = `{"keys":[{"kty":"EC","use":"jwt-svid","kid":"k1","crv":"P-256","x":"x","y":"y"}]}`

func newTrustDomain() *models.SPIFFETrustDomain {
	return &models.SPIFFETrustDomain{Name: " Prod ", TrustDomain: " example.org ", Audiences: []string{" aud ", "", "aud", "other"},
		BundleSource: "", StaticBundle: testSPIFFEBundle, Enabled: true}
}

// TAS-84 znqr.49: what a SPIFFE trust domain must hold.
func TestSPIFFETrustDomainValidate(t *testing.T) {
	d := newTrustDomain()
	d.Normalize()
	require.NoError(t, d.Validate())
	assert.Equal(t, "Prod", d.Name)
	assert.Equal(t, "example.org", d.TrustDomain)
	assert.Equal(t, []string{"aud", "other"}, d.Audiences)
	assert.Equal(t, "static", d.BundleSource, "the default source")

	for name, tc := range map[string]struct {
		mut func(*models.SPIFFETrustDomain)
		err string
	}{
		"no name":            {func(d *models.SPIFFETrustDomain) { d.Name = "" }, "name is required"},
		"scheme":             {func(d *models.SPIFFETrustDomain) { d.TrustDomain = "spiffe://example.org" }, "trust domain must be"},
		"upper case":         {func(d *models.SPIFFETrustDomain) { d.TrustDomain = "Example.org" }, "trust domain must be"},
		"path":               {func(d *models.SPIFFETrustDomain) { d.TrustDomain = "example.org/ns" }, "trust domain must be"},
		"no audience":        {func(d *models.SPIFFETrustDomain) { d.Audiences = nil }, "audience"},
		"bundle not json":    {func(d *models.SPIFFETrustDomain) { d.StaticBundle = "nope" }, "SPIFFE bundle"},
		"bundle no svid key": {func(d *models.SPIFFETrustDomain) { d.StaticBundle = `{"keys":[{"kty":"EC","use":"sig","kid":"k"}]}` }, "no JWT-SVID key"},
		"bundle no kid":      {func(d *models.SPIFFETrustDomain) { d.StaticBundle = `{"keys":[{"kty":"RSA","use":"jwt-svid"}]}` }, "no JWT-SVID key"},
		"https_web plain http": {func(d *models.SPIFFETrustDomain) {
			d.BundleSource, d.BundleEndpointURL = "https_web", "http://spire.example.org/bundle"
		}, "https"},
		"https_web bad ca": {func(d *models.SPIFFETrustDomain) {
			d.BundleSource, d.BundleEndpointURL, d.CABundle = "https_web", "https://spire.example.org/bundle", "not a pem"
		}, "PEM"},
		"https_spiffe comes later": {func(d *models.SPIFFETrustDomain) {
			d.BundleSource, d.BundleEndpointURL = "https_spiffe", "https://spire.example.org/bundle"
		}, "not supported yet: it comes with X.509-SVID support"},
		"unknown source": {func(d *models.SPIFFETrustDomain) { d.BundleSource = "file" }, "static, https_web"},
		"https_web ok": {func(d *models.SPIFFETrustDomain) {
			d.BundleSource, d.BundleEndpointURL, d.StaticBundle = "https_web", "https://spire.example.org/bundle", ""
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTrustDomain()
			tc.mut(d)
			d.Normalize()
			err := d.Validate()
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}

// A bundle may hold only X.509-SVID CAs (TAS-84 znqr.65).
func TestValidateSPIFFEBundle_X509(t *testing.T) {
	cert := func(ca bool) string {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: ca, BasicConstraintsValid: true}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
		require.NoError(t, err)
		return base64.StdEncoding.EncodeToString(der)
	}
	ca := cert(true)
	entry := func(use, x5c string) string {
		return `{"keys":[{"kty":"EC","use":"` + use + `","x5c":[` + x5c + `]}]}`
	}
	assert.NoError(t, models.ValidateSPIFFEBundle(entry("x509-svid", `"`+ca+`"`)))
	for name, bundle := range map[string]string{
		"no certificate":   entry("x509-svid", ""),
		"two certificates": entry("x509-svid", `"`+ca+`","`+ca+`"`),
		"not a CA":         entry("x509-svid", `"`+cert(false)+`"`),
		"not base64":       entry("x509-svid", `"%%"`),
		"another use":      entry("sig", `"`+ca+`"`),
	} {
		assert.ErrorContains(t, models.ValidateSPIFFEBundle(bundle), "no X.509-SVID CA", name)
	}
}

// A pasted bundle with a private key is refused, whichever key holds it and
// whether or not the bundle is used, and the error does not repeat the value.
func TestSPIFFETrustDomain_RefusesPrivateKeys(t *testing.T) {
	const public = `{"kty":"EC","use":"jwt-svid","kid":"k1","crv":"P-256","x":"x","y":"y"}`
	bundles := map[string]string{
		"beside a usable key":  `{"keys":[` + public + `,{"kty":"EC","use":"x509-svid","d":"SECRET"}]}`,
		"a key without a kty":  `{"keys":[{"d":"SECRET"},` + public + `]}`,
		"not a string":         `{"keys":[` + public + `,{"d":{"v":["SECRET"]}}]}`,
		"upper case":           `{"keys":[` + public + `,{"kty":"EC","D":"SECRET"}]}`,
		"an escaped name":      `{"keys":[` + public + `,{"kty":"EC","\u0064":"SECRET"}]}`,
		"repeated keys member": `{"keys":[{"kty":"EC","d":"SECRET"}],"keys":[` + public + `]}`,
		"outside keys":         `{"kty":"EC","d":"SECRET","keys":[` + public + `]}`,
		"after nested values":  `{"keys":[{"x5c":["a",{"b":[]}],"n":1,"kty":"EC","d":"SECRET"},` + public + `]}`,
		"cut off":              `{"keys":[{"kty":"EC","d":"SECRET"},`,
	}
	for _, m := range []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"} {
		bundles["member "+m] = `{"keys":[{"kty":"RSA","use":"jwt-svid","kid":"k1","n":"n","e":"AQAB","` + m + `":"SECRET"}]}`
	}
	for name, bundle := range bundles {
		for _, source := range []string{"static", "https_web"} {
			d := newTrustDomain()
			d.BundleSource, d.BundleEndpointURL, d.StaticBundle = source, "https://spire.example.org/bundle", bundle
			d.Normalize()
			err := d.Validate()
			if !assert.Error(t, err, "%s, %s", name, source) {
				continue
			}
			assert.Contains(t, err.Error(), "holds a private or symmetric key", "%s, %s", name, source)
			assert.Contains(t, err.Error(), "treat that key as exposed", "%s, %s", name, source)
			assert.NotContains(t, err.Error(), "SECRET", "%s, %s", name, source)
		}
	}

	// Values that look like the names are not members.
	d := newTrustDomain()
	d.StaticBundle = `{"spiffe_sequence":1,"keys":[{"kty":"EC","use":"jwt-svid","kid":"d","alg":"k","key_ops":["d","p"],"x":"q","y":"oth"}]}`
	d.Normalize()
	assert.NoError(t, d.Validate())
}

func TestSPIFFETrustDomainStore(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	a, b := newTrustDomain(), newTrustDomain()
	a.Normalize()
	b.Normalize()
	b.Name, b.TrustDomain = "Alpha", "alpha.example"
	require.NoError(t, db.Create(a).Error)
	require.NoError(t, db.Create(b).Error)

	dup := newTrustDomain()
	dup.Normalize()
	assert.Error(t, db.Create(dup).Error, "the trust domain name is unique")

	list, err := models.ListSPIFFETrustDomains(db)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "Alpha", list[0].Name, "by name")
	assert.Equal(t, []string{"aud", "other"}, list[1].Audiences)
}
