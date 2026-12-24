package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const loopbackRegistered = "http://127.0.0.1/callback"

// newLoopbackClient registers a public native client with a loopback
// redirect (RFC 8252) for the code and refresh grants.
func newLoopbackClient(t *testing.T, f *tokenFixture) string {
	t.Helper()
	client, _, err := services.NewOAuthClientService(f.db).CreateClientWithAuthMethod("Native CLI", []string{loopbackRegistered}, &f.user.ID, "mcp",
		"none", []string{"authorization_code", "refresh_token"})
	require.NoError(t, err)
	return client.ClientID
}

func (f *tokenFixture) revoke(form url.Values, headers map[string]string) (int, OAuthErrorResponse) {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for k, v := range headers {
		h[k] = v
	}
	w := performOAuthRequest(f.router, "POST", "/oauth/revoke", form.Encode(), h)
	var oe OAuthErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	return w.Code, oe
}

// The authorization code flow for a native client end to end (znqr.31):
// a loopback redirect on whatever port the client got, PKCE S256, a
// rotating refresh token, and revocation of the grant.
func TestOAuthNativeClientFlow(t *testing.T) {
	f := newTokenFixture(t)
	user := f.user
	f.auth.SimulateAuthenticatedUser = &user
	clientID := newLoopbackClient(t, f)
	appConf := config.Get("")
	prevSite := appConf.SiteURL
	appConf.SiteURL = "http://studio.example.com"
	t.Cleanup(func() { appConf.SiteURL = prevSite })

	redirect := "http://127.0.0.1:53123/callback"
	authorize := func(redirectURI, challenge, method string) *http.Response {
		q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirectURI}, "scope": {"mcp"}, "state": {"st"}}
		if challenge != "" {
			q.Set("code_challenge", challenge)
		}
		if method != "" {
			q.Set("code_challenge_method", method)
		}
		return performOAuthRequest(f.router, "GET", "/oauth/authorize?"+q.Encode(), nil, nil).Result()
	}

	t.Run("plain or missing challenge is refused", func(t *testing.T) {
		assert.Equal(t, http.StatusBadRequest, authorize(redirect, "", "").StatusCode)
		assert.Equal(t, http.StatusBadRequest, authorize(redirect, testPKCEVerifier, "plain").StatusCode)
		assert.Equal(t, http.StatusBadRequest, authorize(redirect, testPKCEChallenge, "").StatusCode, "an omitted method means plain")
	})

	t.Run("a loopback redirect matches on any port, nothing else differs", func(t *testing.T) {
		assert.Equal(t, http.StatusFound, authorize("http://127.0.0.1:1/callback", testPKCEChallenge, "S256").StatusCode)
		for _, bad := range []string{"http://127.0.0.1:53123/other", "http://localhost:53123/callback", "http://[::1]:53123/callback", "https://127.0.0.1:53123/callback", "http://127.0.0.1:53123/callback?x=1"} {
			assert.Equal(t, http.StatusBadRequest, authorize(bad, testPKCEChallenge, "S256").StatusCode, bad)
		}
	})

	var tokens AccessTokenResponse
	t.Run("authorize, consent and token", func(t *testing.T) {
		res := authorize(redirect, testPKCEChallenge, "S256")
		require.Equal(t, http.StatusFound, res.StatusCode)
		consent, err := url.Parse(res.Header.Get("Location"))
		require.NoError(t, err)
		w := performOAuthRequest(f.router, "POST", "/oauth/submit_consent",
			SubmitConsentInput{AuthRequestID: consent.Query().Get("auth_req_id"), Decision: "approved", SelectedAppID: f.appID}, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		back, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1:53123", back.Host, "the code goes to the port the client asked for")
		assert.Equal(t, "st", back.Query().Get("state"))
		code := back.Query().Get("code")
		require.NotEmpty(t, code)

		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {clientID}}
		form.Set("code_verifier", "wrong-verifier-wrong-verifier-wrong-verifier-x")
		status, oe, _ := f.token(form, nil)
		require.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error, "a wrong verifier")

		// A failed verifier does not use up the code (a verifier has 256
		// bits; guessing it is not a risk).
		form.Set("code_verifier", testPKCEVerifier)
		status, _, body := f.token(form, nil)
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &tokens))
		require.NotEmpty(t, tokens.RefreshToken)
	})

	t.Run("refresh rotates and revocation ends the grant", func(t *testing.T) {
		require.NotEmpty(t, tokens.RefreshToken)
		refresh := func(rt string) (int, OAuthErrorResponse, string) {
			return f.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}}, nil)
		}
		status, _, body := refresh(tokens.RefreshToken)
		require.Equal(t, http.StatusOK, status, body)
		var rotated AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &rotated))
		assert.NotEqual(t, tokens.RefreshToken, rotated.RefreshToken)

		// Another client cannot revoke it: 200, nothing revoked.
		status, _ = f.revoke(url.Values{"token": {rotated.RefreshToken}, "client_id": {f.client.ClientID}, "client_secret": {f.clientSecret}}, nil)
		assert.Equal(t, http.StatusOK, status)

		status, _ = f.revoke(url.Values{"token": {rotated.AccessToken}, "token_type_hint": {"access_token"}, "client_id": {clientID}}, nil)
		assert.Equal(t, http.StatusOK, status)
		status, oe, _ := refresh(rotated.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error, "the grant's refresh token went with its access token")

		status, _ = f.revoke(url.Values{"token": {rotated.AccessToken}, "client_id": {clientID}}, nil)
		assert.Equal(t, http.StatusOK, status, "revoking again is not an error")
	})
}

func TestOAuthRevoke_RequestChecks(t *testing.T) {
	f := newTokenFixture(t)
	clientID := newLoopbackClient(t, f)

	status, oe := f.revoke(url.Values{"token": {"x"}}, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "invalid_client", oe.Error)

	status, oe = f.revoke(url.Values{"client_id": {clientID}}, nil)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_request", oe.Error)

	status, oe = f.revoke(url.Values{"token": {"x"}, "client_id": {f.client.ClientID}, "client_secret": {"wrong"}}, nil)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "invalid_client", oe.Error)

	status, _ = f.revoke(url.Values{"token": {"unknown"}, "client_id": {clientID}, "token_type_hint": {"something_else"}}, nil)
	assert.Equal(t, http.StatusOK, status, "an unknown token and hint are still 200")

	w := performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	var md OAuthServerMetadata
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
	assert.True(t, strings.HasSuffix(md.RevocationEndpoint, "/oauth/revoke"), md.RevocationEndpoint)
	methods := []string{"client_secret_post", "client_secret_basic", "none"}
	if oauthcimd.ClientAssertionVerifierOf() != nil { // the Enterprise Edition
		methods = append(methods, oauthcimd.AuthMethodPrivateKeyJWT)
	}
	assert.ElementsMatch(t, methods, md.RevocationEndpointAuthMethods)
}
