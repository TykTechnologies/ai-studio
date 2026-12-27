package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const jwtShaped = "eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJodHRwczovL2lkcCJ9.c2ln"

// lookups scripts how the credential lookups fail; nil asks the service.
type lookups struct {
	services.ServiceInterface
	key, accessToken, app error
}

func (s *lookups) GetCredentialBySecret(secret string) (*models.Credential, error) {
	if s.key != nil {
		return nil, s.key
	}
	return s.ServiceInterface.GetCredentialBySecret(secret)
}

func (s *lookups) GetValidAccessTokenByToken(token string) (*models.AccessToken, error) {
	if s.accessToken != nil {
		return nil, s.accessToken
	}
	return s.ServiceInterface.GetValidAccessTokenByToken(token)
}

func (s *lookups) GetAppByCredentialID(id uint) (*models.App, error) {
	if s.app != nil {
		return nil, s.app
	}
	return s.ServiceInterface.GetAppByCredentialID(id)
}

func assertRefused(t *testing.T, resp *http.Response, body []byte, noRepeat bool) {
	t.Helper()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s", body)
	want := ""
	if noRepeat {
		want = "false"
	}
	assert.Equal(t, want, resp.Header.Get("x-should-retry"), "%s", body)
	assert.NotEmpty(t, resp.Header.Get("WWW-Authenticate"))
}

// Only a credential that is known to be bad tells the client not to repeat
// the request. A lookup that failed says nothing about the credential.
func TestCredentialRefusal_AppKeys(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	svc := &lookups{ServiceInterface: h.proxy.gatewayService}
	h.proxy.credValidator.service = svc
	const ai, rest, unified = "/ai/primary/v1/chat/completions", "/llm/rest/primary/v1/chat/completions", "/v1/chat/completions"
	down := errors.New("dial tcp: connection refused")
	verdict := fmt.Errorf("invalid token: %w", services.ErrCredentialKnownBad)

	cases := []struct {
		name            string
		key, token, app error
		auth            string
		noRepeat        bool
	}{
		{name: "no credential", noRepeat: true},
		{name: "empty bearer", auth: "Bearer ", noRepeat: true},
		{name: "unknown bearer", auth: "Bearer unknown", noRepeat: true},
		{name: "unknown raw key", auth: "unknown", noRepeat: true},
		{name: "the edge's verdict", auth: "Bearer k", key: verdict, token: verdict, noRepeat: true},
		{name: "key lookup fails", auth: "Bearer " + h.apiKey, key: down},
		{name: "raw key lookup fails", auth: h.apiKey, key: down},
		{name: "access token lookup fails", auth: "Bearer unknown", token: down},
		{name: "App lookup fails", auth: "Bearer " + h.apiKey, app: down},
		{name: "App lookup fails, raw key", auth: h.apiKey, app: down},
		{name: "a JWT where token auth is off", auth: "Bearer " + jwtShaped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc.key, svc.accessToken, svc.app = tc.key, tc.token, tc.app
			for _, path := range []string{ai, rest, unified} {
				if path == rest && tc.auth != "" && !strings.HasPrefix(tc.auth, "Bearer ") {
					continue // OpenAI's own key format has no raw key
				}
				var headers []string
				if tc.auth != "" {
					headers = []string{"Authorization", tc.auth}
				}
				body := failoverChatBody
				if path == unified {
					body = `{"model":"primary/gpt-4o","messages":[{"role":"user","content":"hi"}]}`
				}
				resp, respBody := h.send(http.MethodPost, path, body, headers...)
				assertRefused(t, resp, respBody, tc.noRepeat)
			}
		})
	}

	// The key works again once the lookup does.
	svc.key, svc.accessToken, svc.app = nil, nil, nil
	resp, body := h.post(ai, failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Empty(t, resp.Header.Get("x-should-retry"))

	// A key that is switched off.
	require.NoError(t, h.db.Model(&models.Credential{}).Where("id = ?", h.app.CredentialID).Update("active", false).Error)
	for _, auth := range []string{"Bearer " + h.apiKey, h.apiKey} {
		resp, body = h.send(http.MethodPost, ai, failoverChatBody, "Authorization", auth)
		assertRefused(t, resp, body, true)
	}

	// Tools are not LLM routes.
	resp, body = h.send(http.MethodPost, "/tools/some-tool/mcp", `{}`, "Authorization", "Bearer unknown")
	assertRefused(t, resp, body, false)
}

// Refusals of an identity provider's token and of auth plugins can go away by
// themselves; only a request without a credential cannot.
func TestCredentialRefusal_TokenAuthAndPlugins(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	for _, reason := range []tokenauth.Reason{tokenauth.ReasonExpired, tokenauth.ReasonUnknownKey, tokenauth.ReasonUnknownClient} {
		tokens.results["Bearer "+string(reason)] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: reason}
	}
	tokens.results["Bearer svid"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonUntrustedDomain,
		Err: authidentity.NewError(authidentity.ErrInvalidToken, "untrusted")}
	tokens.results[""] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonMissingCredential}
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	const path = "/ai/primary/v1/chat/completions"
	for _, bearer := range []string{"expired", "unknown_key", "unknown_client", "svid", jwtShaped} {
		resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer "+bearer)
		assertRefused(t, resp, body, false)
	}
	resp, body := h.send(http.MethodPost, path, failoverChatBody)
	assertRefused(t, resp, body, true)

	h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: func(*http.Request, AuthTarget, string, string) (AuthResult, error) {
		return AuthResult{Outcome: AuthRejected}, nil
	}})
	resp, body = h.post(path, failoverChatBody)
	assertRefused(t, resp, body, false)
}

// A signed-out agent is told not to repeat the request, so that it asks its
// user to sign in at once.
func TestCredentialRefusal_SignIn(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, at := h.issueSignInToken()
	svc := &lookups{ServiceInterface: h.proxy.gatewayService}
	h.proxy.gatewayService, h.proxy.credValidator.service = svc, svc
	both := func(noRepeat bool, headers ...string) {
		t.Helper()
		for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
			resp, body := h.send(req[0], req[1], claudeBody("claude-opus-5-5"), headers...)
			assertRefused(t, resp, body, noRepeat)
		}
	}
	both(true)
	both(true, signInBearer("unknown")...)

	svc.accessToken = errors.New("dial tcp: connection refused")
	both(false, signInBearer(token)...)
	// An edge's control plane that is too old to look tokens up.
	svc.accessToken = errors.New("invalid or expired access token: the control plane does not look tokens up")
	both(false, signInBearer(token)...)
	svc.accessToken = nil

	require.NoError(t, h.db.Delete(at).Error) // the sign-in has ended
	both(true, signInBearer(token)...)
	assert.Empty(t, h.primaryVendor.calls())
}
