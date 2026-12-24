package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

// anyTokenAuth stands in for the Enterprise token authentication service:
// the trust domain routes only need it to be there.
type anyTokenAuth struct{ tokenauth.Service }

// fakeTrustDomains holds one trust domain (id 1) and fails writes with err.
type fakeTrustDomains struct {
	err     error
	written *models.SPIFFETrustDomain
	userID  uint
}

func (f *fakeTrustDomains) List() ([]models.SPIFFETrustDomain, error) {
	return []models.SPIFFETrustDomain{{ID: 1, Name: "Prod", TrustDomain: "example.org"}}, nil
}

func (f *fakeTrustDomains) Get(id uint) (*models.SPIFFETrustDomain, error) {
	if id != 1 {
		return nil, tokenauth.ErrNotFound
	}
	return &models.SPIFFETrustDomain{ID: 1, Name: "Prod", TrustDomain: "example.org"}, nil
}

func (f *fakeTrustDomains) write(d *models.SPIFFETrustDomain, userID uint) error {
	if f.err != nil {
		return f.err
	}
	f.written, f.userID = d, userID
	return nil
}

func (f *fakeTrustDomains) Create(d *models.SPIFFETrustDomain, userID uint) error {
	d.ID = 2
	return f.write(d, userID)
}
func (f *fakeTrustDomains) Update(d *models.SPIFFETrustDomain, userID uint) error {
	return f.write(d, userID)
}
func (f *fakeTrustDomains) Delete(uint, uint) error { return f.err }

// TAS-84 znqr.49: an Enterprise build with token authentication but no
// trust domains answers 503 on every route; the Community Edition's 402 is
// in TestTokenAuthCommunity_EveryRouteAnswers402.
func TestSPIFFETrustDomains_NotInThisBuild(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	api.tokenAuth, api.trustDomains = anyTokenAuth{}, nil
	for _, rq := range [][2]string{
		{"GET", "/api/v1/token-auth/trust-domains"},
		{"POST", "/api/v1/token-auth/trust-domains"},
		{"GET", "/api/v1/token-auth/trust-domains/1"},
		{"PUT", "/api/v1/token-auth/trust-domains/1"},
		{"DELETE", "/api/v1/token-auth/trust-domains/1"},
	} {
		w := apitest.PerformAuthRequest(api.router, rq[0], rq[1], map[string]any{"name": "x"}, admin.APIKey)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, "%s %s: %s", rq[0], rq[1], w.Body.String())
		assert.Contains(t, w.Body.String(), "not available in this build")
	}
}

// The handlers' requests, responses and error mapping; the rules are the
// Enterprise implementation's.
func TestSPIFFETrustDomains_Handlers(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	fake := &fakeTrustDomains{}
	api.tokenAuth, api.trustDomains = anyTokenAuth{}, fake
	const base = "/api/v1/token-auth/trust-domains"
	in := map[string]any{"name": "Dev", "trust_domain": "dev.org", "audiences": []string{"gw"}, "bundle_source": "https_web",
		"bundle_endpoint_url": "https://spire.dev.org/bundle", "ca_bundle": "pem", "enabled": true}
	do := func(method, path string, body any, want int) string {
		t.Helper()
		w := apitest.PerformAuthRequest(api.router, method, path, body, admin.APIKey)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.String()
	}

	assert.Contains(t, do("GET", base, nil, http.StatusOK), `"trust_domain":"example.org"`)
	do("GET", base+"/1", nil, http.StatusOK)
	do("GET", base+"/9", nil, http.StatusNotFound)
	do("GET", base+"/x", nil, http.StatusBadRequest)

	want := models.SPIFFETrustDomain{ID: 2, Name: "Dev", TrustDomain: "dev.org", Audiences: []string{"gw"}, BundleSource: "https_web",
		BundleEndpointURL: "https://spire.dev.org/bundle", CABundle: "pem", Enabled: true}
	assert.Contains(t, do("POST", base, in, http.StatusCreated), `"id":2`)
	assert.Equal(t, want, *fake.written)
	assert.Equal(t, admin.ID, fake.userID)
	do("PUT", base+"/1", in, http.StatusOK)
	want.ID = 1
	assert.Equal(t, want, *fake.written)
	do("DELETE", base+"/1", nil, http.StatusNoContent)
	do("POST", base, "not an object", http.StatusBadRequest)

	fake.err = tokenauth.Invalidf("trust domain %q is already configured", "dev.org")
	assert.Contains(t, do("POST", base, in, http.StatusBadRequest), "already configured")
	fake.err = tokenauth.ErrNotFound
	do("PUT", base+"/1", in, http.StatusNotFound)
	do("DELETE", base+"/1", nil, http.StatusNotFound)
	fake.err = errors.New("secret detail")
	assert.NotContains(t, do("POST", base, in, http.StatusInternalServerError), "secret detail")
}
