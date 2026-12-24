package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeIDJAG is an Enterprise token auth service as far as the ID-JAG grant
// goes: it answers ValidateIDJAG with result or err.
type fakeIDJAG struct {
	tokenauth.Service
	result   func() *ta.IDJAGResult
	err      error
	audience string
	calls    int
}

func (f *fakeIDJAG) ValidateIDJAG(_ context.Context, _ string, audience string) (*ta.IDJAGResult, error) {
	f.calls++
	f.audience = audience
	if f.err != nil {
		return nil, f.err
	}
	return f.result(), nil
}

// idjagAPIFixture is the token fixture with an issuer that accepts ID-JAGs,
// Alice linked to her subject there, an Agent App, and the fixture's client
// registered for the jwt-bearer grant (not yet bound to the Agent).
type idjagAPIFixture struct {
	*tokenFixture
	issuer    *models.TokenIssuer
	alice     *models.User
	agent     *models.App
	validator *fakeIDJAG
}

func newIDJAGAPIFixture(t *testing.T) *idjagAPIFixture {
	t.Helper()
	f := &idjagAPIFixture{tokenFixture: newTokenFixture(t)}
	f.issuer = &models.TokenIssuer{Name: "Okta", Slug: "okta", IssuerURL: "https://acme.okta.com", Audience: "api://ai", Enabled: true, AcceptIDJAG: true}
	require.NoError(t, f.db.Create(f.issuer).Error)
	f.alice = &models.User{Email: "alice-idjag@example.com", Name: "Alice", EmailVerified: true}
	require.NoError(t, f.db.Create(f.alice).Error)
	_, err := f.api.service.LinkUserExternalIdentity(f.alice.ID, f.issuer.ID, "alice-sub")
	require.NoError(t, err)
	f.agent = &models.App{Name: "Support bot", UserID: f.user.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, f.db.Create(f.agent).Error)
	require.NoError(t, f.db.Model(f.client).Update("grant_types", "authorization_code refresh_token "+ta.JWTBearerGrantType).Error)

	f.validator = &fakeIDJAG{result: func() *ta.IDJAGResult {
		return &ta.IDJAGResult{
			Result: ta.Result{
				IssuerID: f.issuer.ID, IssuerSlug: f.issuer.Slug, ClientID: f.client.ClientID, Subject: "alice-sub",
				Identity: &authidentity.IdentityContext{
					CredentialType: authidentity.CredentialJWT,
					Subject:        &authidentity.Principal{Issuer: f.issuer.IssuerURL, ID: "alice-sub", Verification: authidentity.VerificationVerified},
					Client:         &authidentity.Client{ID: f.client.ClientID},
				},
			},
			Scope:     "mcp",
			ExpiresAt: time.Now().Add(5 * time.Minute),
			Claims:    map[string]any{"sub": "alice-sub"},
		}
	}}
	f.api.tokenAuth = f.validator
	return f
}

func (f *idjagAPIFixture) bind(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.AppTokenBinding{AppID: f.agent.ID, Kind: models.AppBindingOAuthClient,
		ClientID: f.client.ClientID, ApprovalStatus: models.TokenBindingApproved}).Error)
}

func (f *idjagAPIFixture) grant() url.Values {
	return url.Values{
		"grant_type": {ta.JWTBearerGrantType}, "assertion": {"an.id-jag.jwt"},
		"client_id": {f.client.ClientID}, "client_secret": {f.clientSecret},
	}
}

// TAS-84 znqr.39: a bound, confidential client redeems an ID-JAG for an
// access token for its Agent App, acting for the subject's Studio user;
// the assertion is checked against Studio's issuer URL as the audience.
func TestHandleOAuthToken_IDJAG(t *testing.T) {
	f := newIDJAGAPIFixture(t)
	f.bind(t)

	status, _, body := f.token(f.grant(), nil)
	require.Equal(t, http.StatusOK, status, body)
	var resp map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.NotEmpty(t, resp["access_token"])
	assert.NotContains(t, resp, "refresh_token")
	assert.Equal(t, "mcp", resp["scope"])

	tok, err := services.NewAccessTokenService(f.db).GetValidAccessTokenByToken(resp["access_token"].(string))
	require.NoError(t, err)
	assert.Equal(t, models.AccessTokenGrantIDJAG, tok.Grant)
	assert.Equal(t, f.alice.ID, tok.UserID)
	require.NotNil(t, tok.AppID)
	assert.Equal(t, f.agent.ID, *tok.AppID)
	assert.Equal(t, 1, f.validator.calls)
}

// The refusals: each is an OAuth error, and none issues a token.
func TestHandleOAuthToken_IDJAGRefusals(t *testing.T) {
	t.Run("a client that lists the grant but has no Agent binding", func(t *testing.T) {
		// Registration stays open; the token endpoint refuses (lead
		// condition 2).
		f := newIDJAGAPIFixture(t)
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "unauthorized_client", oe.Error)
		assert.Zero(t, f.validator.calls, "refused before the assertion is checked")
	})
	t.Run("a client that did not register the grant", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		require.NoError(t, f.db.Model(f.client).Update("grant_types", "authorization_code refresh_token").Error)
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "unauthorized_client", oe.Error)
	})
	t.Run("a public client", func(t *testing.T) {
		// Registration refuses jwt-bearer to a public client; the token
		// endpoint refuses it too, for a client stored otherwise.
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		require.NoError(t, f.db.Model(f.client).Updates(map[string]any{"token_endpoint_auth_method": "none", "client_secret": ""}).Error)
		form := f.grant()
		form.Del("client_secret")
		status, oe, body := f.token(form, nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "unauthorized_client", oe.Error)
		assert.Zero(t, f.validator.calls, "refused before the assertion is checked")
	})
	t.Run("wrong client secret", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		form := f.grant()
		form.Set("client_secret", "wrong")
		status, oe, body := f.token(form, nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		assert.Equal(t, "invalid_client", oe.Error)
	})
	t.Run("no assertion", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		form := f.grant()
		form.Del("assertion")
		status, oe, body := f.token(form, nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "invalid_request", oe.Error)
	})
	t.Run("suspended Agent", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		require.NoError(t, f.db.Model(f.agent).Update("agent_status", models.AgentStatusSuspended).Error)
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusForbidden, status, body)
		assert.Equal(t, services.IDJAGErrAgentSuspended, oe.Error)
	})
	t.Run("the validator refuses the assertion", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		f.validator.err = &ta.RefusalError{Reason: ta.ReasonWrongType, Err: errors.New("typ JWT")}
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "invalid_grant", oe.Error)
	})
	t.Run("the validator cannot check the assertion", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		for _, err := range []error{
			errors.New("jwks fetch failed"),
			&ta.RefusalError{Reason: ta.ReasonJWKSUnavailable, Err: fmt.Errorf("%w: no keys fetched yet", services.ErrCredentialCheckUnavailable)},
		} {
			f.validator.err = err
			status, oe, body := f.token(f.grant(), nil)
			require.Equal(t, http.StatusServiceUnavailable, status, body)
			assert.Equal(t, "temporarily_unavailable", oe.Error)
		}
	})
	t.Run("the ID-JAG was issued to another client", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		inner := f.validator.result
		f.validator.result = func() *ta.IDJAGResult {
			r := inner()
			r.ClientID = "another-client"
			return r
		}
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "invalid_grant", oe.Error)
	})
	t.Run("an unknown subject", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		inner := f.validator.result
		f.validator.result = func() *ta.IDJAGResult {
			r := inner()
			r.Subject, r.Identity.Subject.ID = "mallory-sub", "mallory-sub"
			r.Claims["sub"] = "mallory-sub"
			return r
		}
		status, oe, body := f.token(f.grant(), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "invalid_grant", oe.Error)
	})
}

// The Community Edition has no ID-JAG validator: the grant is neither
// advertised, registrable nor accepted.
func TestIDJAGGrantNeedsTheValidator(t *testing.T) {
	withDeviceGrant(t, false)
	f := newIDJAGAPIFixture(t)
	f.bind(t)
	f.api.tokenAuth = nil

	status, oe, body := f.token(f.grant(), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	assert.Equal(t, "unsupported_grant_type", oe.Error)

	w := performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var metadata OAuthServerMetadata
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	assert.NotContains(t, metadata.GrantTypesSupported, ta.JWTBearerGrantType)

	f.auth.SimulateAuthenticatedUser = testUserGlobal
	w = performOAuthRequest(f.router, "POST", "/oauth/register_client", gin.H{
		"client_name": "Agent client", "redirect_uris": []string{fixtureRedirect},
		"token_endpoint_auth_method": "client_secret_basic",
		"grant_types":                []string{"authorization_code", ta.JWTBearerGrantType},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var registered RegisterOAuthClientOutput
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &registered))
	assert.Equal(t, []string{"authorization_code"}, registered.GrantTypes)

	f.api.tokenAuth = f.validator
	w = performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	assert.Contains(t, metadata.GrantTypesSupported, ta.JWTBearerGrantType)
}

// In the Enterprise Edition anyone may register a confidential client for
// the grant (it grants nothing until the client is bound to an Agent, see
// TestHandleOAuthToken_IDJAGRefusals); a public client may not.
func TestRegisterOAuthClient_IDJAGGrant(t *testing.T) {
	f := newIDJAGAPIFixture(t)
	f.auth.SimulateAuthenticatedUser = testUserGlobal
	register := func(method string, grants ...string) (int, OAuthErrorResponse, string) {
		w := performOAuthRequest(f.router, "POST", "/oauth/register_client", gin.H{
			"client_name": "Agent client", "redirect_uris": []string{fixtureRedirect},
			"token_endpoint_auth_method": method, "grant_types": grants,
		}, nil)
		var oe OAuthErrorResponse
		_ = json.Unmarshal(w.Body.Bytes(), &oe)
		return w.Code, oe, w.Body.String()
	}

	status, _, body := register("client_secret_basic", "authorization_code", ta.JWTBearerGrantType)
	require.Equal(t, http.StatusCreated, status, body)
	status, _, body = register("client_secret_post", ta.JWTBearerGrantType)
	require.Equal(t, http.StatusCreated, status, body, "the jwt-bearer grant alone is enough")

	status, _, body = register("none", "authorization_code", ta.JWTBearerGrantType)
	require.Equal(t, http.StatusCreated, status, body)
	assert.NotContains(t, body, ta.JWTBearerGrantType, "a public client is registered without the grant")
	status, oe, body := register("none", ta.JWTBearerGrantType)
	require.Equal(t, http.StatusBadRequest, status, body)
	assert.Equal(t, "invalid_client_metadata", oe.Error)
	status, oe, body = register("client_secret_basic", "refresh_token")
	require.Equal(t, http.StatusBadRequest, status, body)
	assert.Equal(t, "invalid_client_metadata", oe.Error)
}
