package proxy

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// issueOAuthToken issues an OAuth access token to the harness App's owner
// for the App, through the client and with the scope given, and returns the
// bearer and its row.
func (h *failoverHarness) issueOAuthToken(clientID, scope string) (string, *models.AccessToken) {
	h.t.Helper()
	require.NoError(h.t, models.EnsureSignInClients(h.db))
	row, code, err := services.NewAuthCodeService(h.db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: clientID, UserID: h.app.UserID, RedirectURI: "http://127.0.0.1/callback",
		Scope: scope, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &h.app.ID,
	})
	require.NoError(h.t, err)
	issued, err := services.NewOAuthTokenService(h.db, time.Hour, time.Hour).RedeemAuthCode(code, row)
	require.NoError(h.t, err)
	var at models.AccessToken
	require.NoError(h.t, h.db.Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).First(&at).Error)
	return issued.AccessToken, &at
}

// issueSignInToken is a Claude Code sign-in token (znqr.32) for the
// harness App, bound to the policy pack eng-default version 7.
func (h *failoverHarness) issueSignInToken() (string, *models.AccessToken) {
	h.t.Helper()
	bearer, at := h.issueOAuthToken(models.SignInClientID(models.AgentTypeClaudeCode), oauthscope.LLM)
	require.Equal(h.t, models.AgentTypeClaudeCode, at.AgentType, "a sign-in token")
	require.NoError(h.t, h.db.Model(at).Updates(map[string]any{"policy_id": "eng-default", "policy_version": "7"}).Error)
	return bearer, at
}

func signInBearer(token string) []string { return []string{"Authorization", "Bearer " + token} }

// A Microgateway (SignInTokensOnLLMRoutes) serves a sign-in token on the
// LLM routes of the App it was approved for, and the analytics record the
// user as the verified subject, the agent type the token is bound to and
// its policy pack (R13).
func TestSignInToken_ServedOnLLMRoutesByTheMicrogateway(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, at := h.issueSignInToken()

	for _, path := range []string{
		"/llm/call/primary/v1/chat/completions",
		"/llm/rest/primary/v1/chat/completions",
		"/ai/primary/v1/chat/completions",
	} {
		resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
	}
	// The unified /v1 rewrites to /ai/ before auth.
	resp, body := h.post("/v1/chat/completions",
		strings.Replace(failoverChatBody, `"model":"gpt-4o"`, `"model":"primary/gpt-4o"`, 1), signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "unified: %s", body)

	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = nil
		require.NoError(t, h.db.Where("app_id = ?", h.app.ID).Find(&recs).Error)
		return len(recs) >= 4
	}, 5*time.Second, 50*time.Millisecond)
	for _, rec := range recs {
		id := rec.AnalyticsIdentity
		require.NotNil(t, id.IdentityUserID)
		assert.Equal(t, at.UserID, *id.IdentityUserID, "the user is the subject")
		assert.Equal(t, models.SignInClientID(models.AgentTypeClaudeCode), id.ClientID, "the sign-in client is the client")
		assert.Equal(t, string(authidentity.VerificationVerified), id.SubjectVerification)
		assert.Equal(t, string(authidentity.CredentialOAuthOpaque), id.CredentialType)
		assert.Equal(t, models.AgentTypeClaudeCode, id.AgentTypeID)
		assert.Equal(t, string(authidentity.AgentTypeToken), id.AgentTypeSource)
		assert.Equal(t, "eng-default", id.ManagedPolicyID)
		assert.Equal(t, "7", id.ManagedPolicyVersion)
		assert.Equal(t, string(authidentity.VerificationVerified), id.ManagedPolicyVerification)
	}
}

// What a Microgateway still refuses on an LLM route: an MCP token, an llm
// token without a sign-in binding, an LLM the App does not hold, a
// datasource, and a token of an inactive App. Studio's embedded gateway
// refuses the sign-in token itself.
func TestSignInToken_LLMRouteRefusals(t *testing.T) {
	t.Parallel()
	const path = "/llm/call/primary/v1/chat/completions"

	t.Run("embedded gateway", func(t *testing.T) {
		t.Parallel()
		h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
		token, _ := h.issueSignInToken()
		resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s", body)
		assert.Empty(t, h.primaryVendor.calls())
	})

	t.Run("microgateway", func(t *testing.T) {
		t.Parallel()
		h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
		h.proxy.credValidator.signInTokensOnLLMRoutes = true

		mcpToken, _ := h.issueOAuthToken(models.SignInClientID(models.AgentTypeClaudeCode), oauthscope.MCP)
		resp, body := h.post(path, failoverChatBody, signInBearer(mcpToken)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "mcp scope: %s", body)

		unbound, at := h.issueSignInToken()
		require.NoError(t, h.db.Model(at).Update("agent_type", "").Error)
		resp, body = h.post(path, failoverChatBody, signInBearer(unbound)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "no binding: %s", body)

		token, _ := h.issueSignInToken()
		resp, body = h.post("/llm/call/fallback/v1/chat/completions", failoverChatBody, signInBearer(token)...)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "an LLM the App does not hold: %s", body)
		resp, body = h.post("/datasource/some-ds", `{}`, signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a datasource: %s", body)

		require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).Update("is_active", false).Error)
		resp, body = h.post(path, failoverChatBody, signInBearer(token)...)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "inactive App: %s", body)

		assert.Empty(t, h.primaryVendor.calls())
		assert.Empty(t, h.fallbackVendor.calls())
	})
}

// The post-auth hook, the policy point, runs for a sign-in token on an LLM
// route with the token's App, as on the app-secret branch; a block stops
// the request before the vendor is called.
func TestSignInToken_PostAuthHookOnLLMRoutes(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, _ := h.issueSignInToken()

	var mu sync.Mutex
	var calls []uint
	block := false
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PostAuth: func(w http.ResponseWriter, r *http.Request, appID uint) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, appID)
		if block {
			w.WriteHeader(http.StatusPaymentRequired)
			return true
		}
		return false
	}})
	const path = "/llm/call/primary/v1/chat/completions"

	resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	mu.Lock()
	assert.Equal(t, []uint{h.app.ID}, calls, "the hook runs once, with the token's App")
	block, calls = true, nil
	mu.Unlock()
	before := len(h.primaryVendor.calls())

	resp, body = h.post(path, failoverChatBody, signInBearer(token)...)
	assert.Equal(t, http.StatusPaymentRequired, resp.StatusCode, "%s", body)
	mu.Lock()
	assert.Equal(t, []uint{h.app.ID}, calls)
	mu.Unlock()
	assert.Len(t, h.primaryVendor.calls(), before, "a blocked request never reaches the vendor")
}

// Only the Microgateway's config turns sign-in tokens on.
func TestSignInTokensOnLLMRoutes_Config(t *testing.T) {
	assert.False(t, New(nil, nil, &Config{}).credValidator.signInTokensOnLLMRoutes)
	assert.True(t, New(nil, nil, &Config{SignInTokensOnLLMRoutes: true}).credValidator.signInTokensOnLLMRoutes)
}
