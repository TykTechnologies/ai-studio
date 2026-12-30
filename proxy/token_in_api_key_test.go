package proxy

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func inAPIKey(token string) []string { return []string{"X-Api-Key", token} }

// tokenLookups is a service that keeps the values looked up as access tokens, and
// fails the lookup with err.
type tokenLookups struct {
	services.ServiceInterface
	mu   sync.Mutex
	seen []string
	err  error
}

func (l *tokenLookups) GetValidAccessTokenByToken(token string) (*models.AccessToken, error) {
	l.mu.Lock()
	l.seen = append(l.seen, token)
	err := l.err
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return l.ServiceInterface.GetValidAccessTokenByToken(token)
}

func (h *failoverHarness) countLookups() *tokenLookups {
	l := &tokenLookups{ServiceInterface: h.proxy.credValidator.service}
	h.proxy.credValidator.service = l
	return l
}

const bridgePath = "/anthropic/primary/v1/messages" // serves Bedrock LLMs only

var (
	anthropicLLMPaths = []string{"/llm/rest/primary/v1/messages", "/llm/call/primary/v1/messages"}
	anthropicPaths    = append([]string{bridgePath}, anthropicLLMPaths...)
)

// A Microgateway serves a sign-in token that a client sends as X-Api-Key to an
// Anthropic endpoint, as it does with a bearer token.
func TestTokenInAPIKey_Served(t *testing.T) {
	var logs lockedBuffer
	prev := log.Logger
	log.Logger = zerolog.New(&logs).Level(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = prev })

	served := func(t *testing.T, h *failoverHarness, vendorCalls func() []vendorCall, paths []string, model string) {
		token, at := h.issueSignInToken()
		for _, path := range paths {
			resp, answer := h.send(http.MethodPost, path, claudeBody(model), inAPIKey(token)...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, answer)
		}
		calls := vendorCalls()
		require.Len(t, calls, len(paths))
		for _, c := range calls {
			assert.NotContains(t, fmt.Sprint(c.Headers), token, "the vendor doesn't get the token")
		}
		var recs []models.LLMChatRecord
		require.Eventually(t, func() bool {
			recs = nil
			return h.db.Where("app_id = ?", h.app.ID).Find(&recs).Error == nil && len(recs) >= len(paths)
		}, 5*time.Second, 50*time.Millisecond)
		for _, rec := range recs {
			require.NotNil(t, rec.IdentityUserID)
			assert.Equal(t, at.UserID, *rec.IdentityUserID)
			assert.Equal(t, models.AgentTypeClaudeCode, rec.AgentTypeID)
		}
		assert.NotContains(t, logs.String(), token)
	}
	t.Run("Anthropic LLM", func(t *testing.T) {
		h := ingressHarness(t, nil)
		served(t, h, h.primaryVendor.calls, anthropicLLMPaths, "claude-opus-5-5")
	})
	t.Run("Bedrock LLM behind the bridge", func(t *testing.T) {
		h, vendor := converseHarness(t, false)
		h.proxy.credValidator.signInTokensOnLLMRoutes = true
		served(t, h, vendor.calls, []string{bridgePath}, "anthropic.claude-3")
	})
}

// Whatever a token is refused for as a bearer token, it is refused for in
// X-Api-Key, with the same answer.
func TestTokenInAPIKey_RefusedLikeABearerToken(t *testing.T) {
	t.Parallel()
	fresh := func(h *failoverHarness, change func(at *models.AccessToken)) string {
		token, at := h.issueSignInToken()
		if change != nil {
			change(at)
		}
		return token
	}
	for name, tc := range map[string]struct {
		prepare func(h *failoverHarness) string
		llm     string
		want    int
	}{
		"for MCP": {func(h *failoverHarness) string {
			token, _ := h.issueOAuthToken(models.SignInClientID(models.AgentTypeClaudeCode), oauthscope.MCP)
			return token
		}, "primary", http.StatusUnauthorized},
		"no binding": {func(h *failoverHarness) string {
			return fresh(h, func(at *models.AccessToken) { require.NoError(h.t, h.db.Model(at).Update("agent_type", "").Error) })
		}, "primary", http.StatusUnauthorized},
		"no App": {func(h *failoverHarness) string {
			return fresh(h, func(at *models.AccessToken) { require.NoError(h.t, h.db.Model(at).Update("app_id", nil).Error) })
		}, "primary", http.StatusUnauthorized},
		"another user's App": {func(h *failoverHarness) string {
			return fresh(h, func(at *models.AccessToken) {
				other, err := services.NewService(h.db).CreateUser(services.UserDTO{Email: "other@example.com", Name: "other", Password: "password123"})
				require.NoError(h.t, err)
				require.NoError(h.t, h.db.Model(at).Update("user_id", other.ID).Error)
			})
		}, "primary", http.StatusUnauthorized},
		"an LLM that the App doesn't have": {func(h *failoverHarness) string { return fresh(h, nil) }, "fallback", http.StatusForbidden},
		"inactive App": {func(h *failoverHarness) string {
			require.NoError(h.t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).Update("is_active", false).Error)
			return fresh(h, nil)
		}, "primary", http.StatusForbidden},
		"disabled user": {func(h *failoverHarness) string {
			token := fresh(h, nil)
			require.NoError(h.t, h.db.Model(&models.User{}).Where("id = ?", h.app.UserID).Update("disabled", true).Error)
			return token
		}, "primary", http.StatusForbidden},
		"agent App": {func(h *failoverHarness) string {
			h.proxy.credValidator.SetAuthHooks(&AuthHooks{AgentApp: func(id uint) bool { return id == h.app.ID }})
			return fresh(h, nil)
		}, "primary", http.StatusUnauthorized},
		"an endpoint with token authentication, without App keys": {func(h *failoverHarness) string {
			h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: func(*http.Request, AuthTarget, string) TokenAuthResult {
				return TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonUnknownIssuer}
			}})
			return fresh(h, nil)
		}, "primary", http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := ingressHarness(t, nil)
			token := tc.prepare(h)
			for _, prefix := range []string{"/llm/rest/", "/anthropic/"} {
				path := prefix + tc.llm + "/v1/messages"
				want, wantBody := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), signInBearer(token)...)
				got, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(token)...)
				assert.Equal(t, tc.want, got.StatusCode, "%s: %s", path, body)
				assert.Equal(t, want.StatusCode, got.StatusCode, path)
				assert.Equal(t, string(wantBody), string(body), path)
				assert.Equal(t, want.Header.Get("WWW-Authenticate"), got.Header.Get("WWW-Authenticate"), path)
			}
			assert.Empty(t, h.primaryVendor.calls())
			assert.Empty(t, h.fallbackVendor.calls())
		})
	}
}

// A token that isn't valid is a wrong App key: a client need not try it again.
func TestTokenInAPIKey_NotValid(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	expired, at := h.issueSignInToken()
	require.NoError(t, h.db.Model(at).Update("expires_at", time.Now().Add(-time.Minute)).Error)
	unknown := services.AccessTokenPrefix + strings.Repeat("0", 64)
	for _, token := range []string{expired, unknown} {
		for _, path := range anthropicPaths {
			resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(token)...)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", path, body)
			assert.Equal(t, "false", resp.Header.Get(shouldRetryHeader), path)
		}
	}
	// It may be valid if the control plane could not be asked.
	h.countLookups().err = services.ErrCredentialCheckUnavailable
	resp, body := h.send(http.MethodPost, anthropicLLMPaths[0], claudeBody("claude-opus-5-5"), inAPIKey(unknown)...)
	bearer, _ := h.send(http.MethodPost, anthropicLLMPaths[0], claudeBody("claude-opus-5-5"), signInBearer(unknown)...)
	assert.Equal(t, bearer.StatusCode, resp.StatusCode, "%s", body)
	assert.Empty(t, resp.Header.Get(shouldRetryHeader))
	assert.Empty(t, h.primaryVendor.calls())
}

// Studio's embedded gateway takes no sign-in token on an LLM route, whichever
// header it is in, and looks none up.
func TestTokenInAPIKey_EmbeddedGateway(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = false
	token, _ := h.issueSignInToken()
	l := h.countLookups()
	for _, path := range anthropicPaths {
		resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", path, body)
	}
	assert.Empty(t, l.seen)
	assert.Empty(t, h.primaryVendor.calls())
}

// App keys are served as before, and are not looked up as tokens. One that
// looks like a token is, and is still an App key.
func TestTokenInAPIKey_AppKeys(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	l := h.countLookups()
	for _, path := range anthropicLLMPaths {
		resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(h.apiKey)...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
		resp, _ = h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey("wrong")...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, path)
	}
	assert.Empty(t, l.seen)

	odd := services.AccessTokenPrefix + "an-app-key"
	var cred models.Credential
	require.NoError(t, h.db.First(&cred, h.app.CredentialID).Error)
	cred.Secret = odd
	require.NoError(t, cred.Update(h.db))
	for _, path := range anthropicLLMPaths {
		resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(odd)...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
	}
	assert.NotEmpty(t, l.seen)
}

// An Authorization header decides, and other endpoints don't read X-Api-Key.
func TestTokenInAPIKey_OnlyWhereItIsRead(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	l := h.countLookups()
	for _, authorization := range []string{"Bearer wrong", "wrong"} {
		for _, path := range anthropicPaths {
			resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), "X-Api-Key", token, "Authorization", authorization)
			assert.NotEqual(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
		}
	}
	for _, path := range []string{"/ai/primary/v1/chat/completions", "/tools/t/mcp", "/datasource/d", "/llm/call/missing/v1/messages"} {
		resp, body := h.send(http.MethodPost, path, `{}`, inAPIKey(token)...)
		assert.GreaterOrEqual(t, resp.StatusCode, 400, "%s: %s", path, body)
	}
	o := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), noFailover)
	o.proxy.credValidator.signInTokensOnLLMRoutes = true
	openAIToken, _ := o.issueSignInToken()
	resp, body := o.send(http.MethodPost, "/llm/call/primary/v1/chat/completions", failoverChatBody, inAPIKey(openAIToken)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "an OpenAI LLM: %s", body)
	assert.NotContains(t, l.seen, token)
	assert.Empty(t, h.primaryVendor.calls())
	assert.Empty(t, o.primaryVendor.calls())
}

// Auth plugins alone authenticate the endpoints they are attached to. They get
// no valid access token, and any other value as they did before.
func TestTokenInAPIKey_AuthPlugins(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	odd := services.AccessTokenPrefix + "of-the-identity-provider"
	plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
	plugins.accept[odd] = h.app.ID
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: plugins.hook, AuthPluginsAttached: func(target AuthTarget) (bool, error) {
		return plugins.attached[target.Kind+":"+target.Slug], nil
	}})
	for _, path := range anthropicPaths {
		resp, body := h.send(http.MethodPost, path, claudeBody("claude-opus-5-5"), inAPIKey(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", path, body)
	}
	assert.Zero(t, plugins.callCount(), "the plugins never see the token")
	assert.Empty(t, h.primaryVendor.calls())

	resp, body := h.send(http.MethodPost, anthropicLLMPaths[0], claudeBody("claude-opus-5-5"), inAPIKey(odd)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	require.Equal(t, 1, plugins.callCount())
	assert.Equal(t, odd, plugins.calls[0].Credential)
	assert.Equal(t, CredTypeAPIKey, plugins.calls[0].CredType)
}
