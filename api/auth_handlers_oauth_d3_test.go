package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// TAS-89 QA D3: a failed Basic authentication is challenged (RFC 6749
// section 5.2), and the token endpoint accepts only the client
// authentication method and grant types the client registered.

func (f *tokenFixture) tokenResponse(form url.Values, headers map[string]string) (*http.Response, OAuthErrorResponse) {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for k, v := range headers {
		h[k] = v
	}
	w := performOAuthRequest(f.router, "POST", "/oauth/token", form.Encode(), h)
	var oe OAuthErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	return w.Result(), oe
}

func (f *tokenFixture) basicForm(code string) url.Values {
	v := f.form(code, testPKCEVerifier)
	v.Del("client_secret")
	v.Del("client_id") // the Basic header carries it
	return v
}

func TestHandleOAuthToken_BasicFailureIsChallenged(t *testing.T) {
	f := newTokenFixture(t)
	require.NoError(t, f.db.Model(f.client).Update("token_endpoint_auth_method", "client_secret_basic").Error)

	for name, header := range map[string]map[string]string{
		"wrong secret":   basicHeader(f.client.ClientID, "wrong"),
		"unknown client": basicHeader("no-such-client", "x"),
		"undecodable":    {"Authorization": "Basic !!!"},
	} {
		t.Run(name, func(t *testing.T) {
			resp, oe := f.tokenResponse(f.basicForm(f.code(t, testPKCEChallenge)), header)
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.Equal(t, "invalid_client", oe.Error)
			assert.Equal(t, `Basic realm="oauth", charset="UTF-8"`, resp.Header.Get("WWW-Authenticate"))
		})
	}

	// A failed client_secret_post is not challenged: no Authorization header
	// was used.
	f2 := newTokenFixture(t)
	form := f2.form(f2.code(t, testPKCEChallenge), testPKCEVerifier)
	form.Set("client_secret", "wrong")
	resp, oe := f2.tokenResponse(form, nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, "invalid_client", oe.Error)
	assert.Empty(t, resp.Header.Get("WWW-Authenticate"))
}

func TestHandleOAuthToken_ClientAuthMethod(t *testing.T) {
	// A confidential client may use either secret method, whatever it
	// registered: the MCP TypeScript SDK 1.17.5 registers
	// client_secret_post (or nothing) and then sends Basic, because the
	// metadata lists client_secret_basic first (midsommar-clean-vhgj.184).
	t.Run("a client_secret_post client may use Basic", func(t *testing.T) {
		f := newTokenFixture(t)
		resp, _ := f.tokenResponse(f.basicForm(f.code(t, testPKCEChallenge)), basicHeader(f.client.ClientID, f.clientSecret))
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})
	t.Run("a client_secret_basic client may post its secret", func(t *testing.T) {
		f := newTokenFixture(t)
		require.NoError(t, f.db.Model(f.client).Update("token_endpoint_auth_method", "client_secret_basic").Error)
		resp, _ := f.tokenResponse(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})
	t.Run("a wrong secret is refused by either method", func(t *testing.T) {
		f := newTokenFixture(t)
		resp, oe := f.tokenResponse(f.basicForm(f.code(t, testPKCEChallenge)), basicHeader(f.client.ClientID, "wrong"))
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "invalid_client", oe.Error)
		form := f.form(f.code(t, testPKCEChallenge), testPKCEVerifier)
		form.Set("client_secret", "wrong")
		resp, oe = f.tokenResponse(form, nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "invalid_client", oe.Error)
	})
	t.Run("a public client may not authenticate with a secret", func(t *testing.T) {
		f := newTokenFixture(t)
		require.NoError(t, f.db.Model(f.client).Update("token_endpoint_auth_method", "none").Error)
		resp, oe := f.tokenResponse(f.basicForm(f.code(t, testPKCEChallenge)), basicHeader(f.client.ClientID, f.clientSecret))
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "invalid_client", oe.Error)
		resp, oe = f.tokenResponse(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "invalid_client", oe.Error)
	})
	t.Run("a confidential client may not leave its secret out", func(t *testing.T) {
		f := newTokenFixture(t)
		form := f.form(f.code(t, testPKCEChallenge), testPKCEVerifier)
		form.Del("client_secret")
		resp, oe := f.tokenResponse(form, nil)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "invalid_client", oe.Error)
	})
	t.Run("a client registered before 2.4 may use either secret method", func(t *testing.T) {
		f := newTokenFixture(t)
		require.NoError(t, f.db.Model(f.client).Updates(map[string]interface{}{"token_endpoint_auth_method": "", "grant_types": ""}).Error)
		resp, _ := f.tokenResponse(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		resp, _ = f.tokenResponse(f.basicForm(f.code(t, testPKCEChallenge)), basicHeader(f.client.ClientID, f.clientSecret))
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})
}

func TestHandleOAuthToken_RegisteredGrantTypesEnforced(t *testing.T) {
	refresh := func(t *testing.T, f *tokenFixture) (*http.Response, OAuthErrorResponse) {
		t.Helper()
		resp, _ := f.tokenResponse(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var issued AccessTokenResponse
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&issued))
		require.NotEmpty(t, issued.RefreshToken)
		return f.tokenResponse(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {issued.RefreshToken},
			"client_id": {f.client.ClientID}, "client_secret": {f.clientSecret}}, nil)
	}

	t.Run("a client registered for authorization_code only cannot refresh", func(t *testing.T) {
		f := newTokenFixture(t)
		require.NoError(t, f.db.Model(f.client).Update("grant_types", "authorization_code").Error)
		resp, oe := refresh(t, f)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, "unauthorized_client", oe.Error)
	})
	t.Run("the default grant types include refresh_token", func(t *testing.T) {
		f := newTokenFixture(t)
		assert.Equal(t, "authorization_code refresh_token", f.client.GrantTypes)
		resp, oe := refresh(t, f)
		assert.Equal(t, http.StatusOK, resp.StatusCode, oe.ErrorDescription)
	})
	t.Run("a client registered before 2.4 may refresh", func(t *testing.T) {
		f := newTokenFixture(t)
		require.NoError(t, f.db.Model(f.client).Update("grant_types", "").Error)
		resp, oe := refresh(t, f)
		assert.Equal(t, http.StatusOK, resp.StatusCode, oe.ErrorDescription)
	})
}

// Registration stores the method and grant types, echoes the stored values
// and refuses unknown ones with invalid_client_metadata (RFC 7591).
func TestHandleRegisterOAuthClient_AuthMethodAndGrantTypes(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	mockAuthSvc.SimulateAuthenticatedUser = testUserGlobal
	register := func(body gin.H) (int, map[string]interface{}) {
		body["client_name"] = "D3 client"
		body["redirect_uris"] = []string{"https://client.example.com/cb"}
		w := performOAuthRequest(router, "POST", "/oauth/register_client", body, nil)
		var out map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	stored := func(t *testing.T, clientID string) models.OAuthClient {
		var c models.OAuthClient
		require.NoError(t, apiInstance.config.DB.Where("client_id = ?", clientID).First(&c).Error)
		return c
	}

	// An omitted method is client_secret_basic (RFC 7591 section 2).
	code, out := register(gin.H{})
	require.Equal(t, http.StatusCreated, code, out)
	assert.Equal(t, "client_secret_basic", out["token_endpoint_auth_method"])
	assert.Equal(t, []interface{}{"authorization_code", "refresh_token"}, out["grant_types"])
	c := stored(t, out["client_id"].(string))
	assert.Equal(t, "client_secret_basic", c.TokenEndpointAuthMethod)
	assert.Equal(t, "authorization_code refresh_token", c.GrantTypes)

	code, out = register(gin.H{"token_endpoint_auth_method": "client_secret_basic", "grant_types": []string{"authorization_code"}})
	require.Equal(t, http.StatusCreated, code, out)
	assert.Equal(t, "client_secret_basic", out["token_endpoint_auth_method"])
	assert.Equal(t, []interface{}{"authorization_code"}, out["grant_types"])
	c = stored(t, out["client_id"].(string))
	assert.Equal(t, "client_secret_basic", c.TokenEndpointAuthMethod)
	assert.Equal(t, "authorization_code", c.GrantTypes)

	// Grant types that are not offered are left out, and the answer says so.
	code, out = register(gin.H{"grant_types": []string{"authorization_code", "refresh_token", "client_credentials", "refresh_token"}})
	require.Equal(t, http.StatusCreated, code, out)
	assert.Equal(t, []interface{}{"authorization_code", "refresh_token"}, out["grant_types"])
	assert.Equal(t, "authorization_code refresh_token", stored(t, out["client_id"].(string)).GrantTypes)

	for name, body := range map[string]gin.H{
		"unknown auth method":      {"token_endpoint_auth_method": "private_key_jwt"},
		"only unknown grant types": {"grant_types": []string{"client_credentials"}},
		"refresh without the code": {"grant_types": []string{"refresh_token"}},
		"implicit is not offered":  {"grant_types": []string{"implicit"}},
	} {
		t.Run(name, func(t *testing.T) {
			code, out := register(body)
			assert.Equal(t, http.StatusBadRequest, code)
			assert.Equal(t, "invalid_client_metadata", out["error"])
		})
	}
}
