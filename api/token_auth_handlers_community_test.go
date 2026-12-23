//go:build !enterprise
// +build !enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	tokenauthpkg "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenAuthRoutes is every token-auth route (TAS-51).
var tokenAuthRoutes = []struct{ method, path string }{
	{"GET", "/api/v1/token-auth/issuer-options"},
	{"GET", "/api/v1/token-auth/issuers"},
	{"POST", "/api/v1/token-auth/issuers"},
	{"GET", "/api/v1/token-auth/issuers/1"},
	{"PUT", "/api/v1/token-auth/issuers/1"},
	{"DELETE", "/api/v1/token-auth/issuers/1"},
	{"POST", "/api/v1/token-auth/issuers/1/test"},
	{"GET", "/api/v1/token-auth/trust-domains"},
	{"POST", "/api/v1/token-auth/trust-domains"},
	{"GET", "/api/v1/token-auth/trust-domains/1"},
	{"PUT", "/api/v1/token-auth/trust-domains/1"},
	{"DELETE", "/api/v1/token-auth/trust-domains/1"},
	{"GET", "/api/v1/token-auth/settings"},
	{"PUT", "/api/v1/token-auth/settings"},
	{"GET", "/api/v1/token-auth/template-mappings"},
	{"POST", "/api/v1/token-auth/template-mappings"},
	{"PUT", "/api/v1/token-auth/template-mappings/1"},
	{"DELETE", "/api/v1/token-auth/template-mappings/1"},
	{"GET", "/api/v1/llms/1/token-auth"},
	{"PUT", "/api/v1/llms/1/token-auth"},
	{"GET", "/api/v1/datasources/1/token-auth"},
	{"PUT", "/api/v1/datasources/1/token-auth"},
	{"GET", "/api/v1/tools/1/token-auth"},
	{"PUT", "/api/v1/tools/1/token-auth"},
	{"GET", "/api/v1/model-routers/1/token-auth"},
	{"PUT", "/api/v1/model-routers/1/token-auth"},
	{"GET", "/api/v1/semantic-routers/1/token-auth"},
	{"PUT", "/api/v1/semantic-routers/1/token-auth"},
	{"GET", "/api/v1/plugins/1/token-auth"},
	{"PUT", "/api/v1/plugins/1/token-auth"},
	{"GET", "/api/v1/apps/1/token-binding"},
	{"PUT", "/api/v1/apps/1/token-binding"},
	{"DELETE", "/api/v1/apps/1/token-binding"},
	{"POST", "/api/v1/apps/1/token-binding/approve"},
	{"POST", "/api/v1/apps/1/token-binding/reject"},
	{"GET", "/api/v1/users/1/external-identities"},
	{"POST", "/api/v1/users/1/external-identities"},
	{"DELETE", "/api/v1/users/1/external-identities/1"},
}

func TestTokenAuthCommunity_EveryRouteAnswers402(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	require.False(t, tokenauth.IsEnterpriseAvailable())

	for _, rq := range tokenAuthRoutes {
		w := apitest.PerformAuthRequest(api.router, rq.method, rq.path, map[string]any{}, admin.APIKey)
		require.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", rq.method, rq.path, w.Body.String())
		assert.Equal(t, authz.CodeEnterpriseRequired, decodeErrorCode(t, w.Body.Bytes()), "%s %s", rq.method, rq.path)
	}

	w := apitest.PerformAuthRequest(api.router, "GET", "/common/system", nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code)
	var sys struct {
		Edition string `json:"edition"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sys))
	assert.Equal(t, "community", sys.Edition, "the console hides the page in the Community Edition")
}

// The permission check runs before the 402, so a user without the
// permission learns nothing about the edition.
func TestTokenAuthCommunity_NonAdminIsForbiddenFirst(t *testing.T) {
	api, _, member := setupAuthzAPI(t)
	for _, p := range []string{"/api/v1/token-auth/issuers", "/api/v1/token-auth/settings", "/api/v1/token-auth/template-mappings"} {
		w := apitest.PerformAuthRequest(api.router, "GET", p, nil, member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, p)
	}
}

// An entra issuer is never read with the generic rules in the Community
// Edition (znqr.23): the issuer routes refuse it with 402, so it cannot be
// saved, and no token validator is registered, so no token of any issuer
// has its identity derived (an endpoint with token auth answers 503,
// proxy.TokenAuthUnavailable).
func TestTokenAuthCommunity_EntraIssuerRefused(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, "POST", "/api/v1/token-auth/issuers", map[string]any{
		"name": "Entra", "slug": "entra", "issuer_url": "https://login.microsoftonline.com/t/v2.0",
		"audience": "api://ai", "adapter": tokenauthpkg.AdapterEntra, "enabled": true,
	}, admin.APIKey)
	require.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
	assert.Equal(t, authz.CodeEnterpriseRequired, decodeErrorCode(t, w.Body.Bytes()))
	var n int64
	require.NoError(t, api.service.DB.Model(&models.TokenIssuer{}).Count(&n).Error)
	assert.Zero(t, n, "nothing was saved")

	assert.False(t, tokenauthpkg.Available(), "no token validator: no identity is derived from any token")
	assert.Nil(t, tokenauthpkg.New())
}
