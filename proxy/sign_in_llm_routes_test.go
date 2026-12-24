package proxy

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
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
		return h.db.Where("app_id = ?", h.app.ID).Find(&recs).Error == nil && len(recs) >= 4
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

		// The other way round: a sign-in token (scope llm) is refused on a
		// tool's MCP transports for its scope, and on the REST tool route
		// as every OAuth token is.
		signIn, _ := h.issueSignInToken()
		for _, mcpPath := range []string{"/tools/some-tool/mcp", "/tools/some-tool/mcp/sse", "/tools/some-tool/mcp/message"} {
			resp, body = h.post(mcpPath, `{}`, signInBearer(signIn)...)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", mcpPath, body)
			assert.Contains(t, string(body), "insufficient scope", "%s is refused for the token's scope", mcpPath)
		}
		resp, body = h.post("/tools/some-tool", `{}`, signInBearer(signIn)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "the REST tool route: %s", body)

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
	// A copy taken in the hook: Middleware applies the sources to the
	// same identity after it.
	var seen AuthIdentity
	var seenType authidentity.AgentType
	var seenPolicy authidentity.ManagedPolicy
	block := false
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PostAuth: func(w http.ResponseWriter, r *http.Request, appID uint) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, appID)
		if id := AuthIdentityFromContext(r.Context()); id != nil {
			seen = *id
			if id.AgentType != nil {
				seenType = *id.AgentType
			}
			if id.ManagedPolicy != nil {
				seenPolicy = *id.ManagedPolicy
			}
		}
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
	// The policy point sees the token's verified agent type and policy pack.
	assert.Equal(t, authidentity.MethodOAuth, seen.Method)
	assert.Equal(t, models.AgentTypeClaudeCode, seenType.ID, "the hook sees the agent type")
	assert.Equal(t, authidentity.AgentTypeToken, seenType.Source)
	assert.Equal(t, "eng-default", seenPolicy.ID, "the hook sees the policy pack")
	assert.Equal(t, "7", seenPolicy.Version)
	assert.Equal(t, authidentity.VerificationVerified, seenPolicy.Verification)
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

// getWith sends a GET with the headers given (name, value pairs).
func (h *failoverHarness) getWith(path string, headers ...string) (*http.Response, []byte) {
	h.t.Helper()
	return h.send(http.MethodGet, path, "", headers...)
}

// send sends a request with the method, body and headers given (name,
// value pairs), and no default credential.
func (h *failoverHarness) send(method, path, body string, headers ...string) (*http.Response, []byte) {
	h.t.Helper()
	req, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(h.port)+path, strings.NewReader(body))
	require.NoError(h.t, err)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(h.t, err)
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	require.NoError(h.t, err)
	return resp, respBody
}

// An endpoint with auth plugins is authenticated by them alone (as
// TestAuthPlugins_LLMListIsAuthoritative pins for app keys), and they never
// see a sign-in token: a Microgateway refuses it there, on every LLM route
// form, and serves it on an endpoint without. Fail closed: a lookup that
// fails is a 503, and CustomAuth without AuthPluginsAttached refuses.
func TestSignInToken_RefusedOnAuthPluginEndpoints(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, _ := h.issueSignInToken()
	plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")

	var mu sync.Mutex
	attached := func(target AuthTarget) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return plugins.attached[target.Kind+":"+target.Slug], nil
	}
	setAttached := func(f func(AuthTarget) (bool, error)) {
		h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: plugins.hook, AuthPluginsAttached: f})
	}
	unified := strings.Replace(failoverChatBody, `"model":"gpt-4o"`, `"model":"primary/gpt-4o"`, 1)
	routes := []struct{ path, body string }{
		{"/llm/call/primary/v1/chat/completions", failoverChatBody},
		{"/llm/rest/primary/v1/chat/completions", failoverChatBody},
		{"/ai/primary/v1/chat/completions", failoverChatBody},
		{"/v1/chat/completions", unified},
	}

	setAttached(attached)
	for _, rt := range routes {
		resp, body := h.post(rt.path, rt.body, signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "plugins attached, %s: %s", rt.path, body)
	}
	assert.Zero(t, plugins.callCount(), "the plugins are never handed the sign-in token")

	setAttached(func(AuthTarget) (bool, error) { return false, nil })
	for _, rt := range routes {
		resp, body := h.post(rt.path, rt.body, signInBearer(token)...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "no plugins, %s: %s", rt.path, body)
	}
	served := len(h.primaryVendor.calls())
	assert.Equal(t, len(routes), served)

	setAttached(func(AuthTarget) (bool, error) { return false, errors.New("plugin registry down") })
	resp, body := h.post(routes[0].path, routes[0].body, signInBearer(token)...)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "lookup fails: %s", body)

	setAttached(nil)
	resp, body = h.post(routes[0].path, routes[0].body, signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "CustomAuth with no way to ask: %s", body)

	assert.Len(t, h.primaryVendor.calls(), served, "no refused request reaches the vendor")
}

// GET {base}/models is served for a sign-in token on a Microgateway and
// lists only the App's LLMs; the embedded gateway refuses it.
func TestSignInToken_ModelList(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	token, _ := h.issueSignInToken()

	resp, body := h.getWith("/v1/models", signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "embedded gateway: %s", body)

	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	resp, body = h.getWith("/v1/models", signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), `"primary/`, "the App's LLM is listed")
	assert.NotContains(t, string(body), `"fallback/`, "an LLM the App does not hold is not")

	// Only GET is the model list: any other method on the path is not an
	// LLM request, so the OAuth branch refuses the token before routing.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, body = h.send(method, "/v1/models", `{}`, signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s /v1/models: %s", method, body)
	}
}

// The /anthropic/{slug}/ route authenticates a sign-in token like the other
// LLM routes: the post-auth hook runs with the token's App (it blocks, so
// the OpenAI-shaped test vendor is never asked to speak Anthropic).
func TestSignInToken_AnthropicRoute(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, _ := h.issueSignInToken()

	var mu sync.Mutex
	var calls []uint
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PostAuth: func(w http.ResponseWriter, r *http.Request, appID uint) bool {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, appID)
		w.WriteHeader(http.StatusPaymentRequired)
		return true
	}})
	const msg = `{"model":"gpt-4o","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`

	resp, body := h.post("/anthropic/primary/v1/messages", msg, signInBearer(token)...)
	assert.Equal(t, http.StatusPaymentRequired, resp.StatusCode, "%s", body)
	resp, body = h.post("/anthropic/fallback/v1/messages", msg, signInBearer(token)...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "an LLM the App does not hold: %s", body)
	mu.Lock()
	assert.Equal(t, []uint{h.app.ID}, calls)
	mu.Unlock()
}

// TAS-84 znqr.171 (R13): a sign-in token reaches only the App its binding
// gives it: bound to a project, its user's member App there; bound to
// none, a standalone App. The four cases, on a Microgateway's validator
// (the hub refuses the same, grpc TestControlServer_SignInTokenApps).
func TestSignInToken_ProjectBindingSelectsTheApp(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	require.NoError(t, models.EnsureSignInClients(h.db))
	service := services.NewService(h.db)

	project := func(name string) uint {
		p := models.Project{Name: name, BudgetCode: strings.ToUpper(name), Status: models.ProjectStatusActive}
		require.NoError(t, h.db.Create(&p).Error)
		return p.ID
	}
	memberApp := func(name string, projectID uint) uint {
		app, err := service.CreateApp(name, "", h.app.UserID, nil, []uint{h.primary.ID}, nil, nil, nil, nil)
		require.NoError(t, err)
		require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumns(map[string]any{
			"managed_by_project": true, "project_id": projectID, "kind": models.AppKindProjectMember}).Error)
		return app.ID
	}
	n := 0
	token := func(appID uint, projectID *uint) string {
		n++
		raw := fmt.Sprintf("%s%064x", services.AccessTokenPrefix, n)
		require.NoError(t, h.db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
			UserID: h.app.UserID, Scope: oauthscope.LLM, ExpiresAt: time.Now().Add(time.Hour), AppID: &appID,
			SignInBinding: models.SignInBinding{AgentType: models.AgentTypeClaudeCode, ProjectID: projectID}}).Error)
		return raw
	}
	agentApp := func(name string, projectID uint, owner string) uint {
		id := memberApp(name, projectID)
		require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", id).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "owner_type": owner, "agent_type": models.AgentTypeClaudeCode,
			"agent_status": models.AgentStatusActive}).Error)
		return id
	}
	alpha, beta := project("alpha"), project("beta")
	alphaApp, betaApp := memberApp("alpha app", alpha), memberApp("beta app", beta)
	// An agent's member App in alpha (its project owns it), and an agent
	// App in alpha that names the user as owner: neither is the user's.
	alphaAgent := agentApp("alpha agent", alpha, models.AppOwnerProject)
	alphaUserAgent := agentApp("alpha user agent", alpha, models.AppOwnerUser)
	const path = "/llm/call/primary/v1/chat/completions"

	for _, c := range []struct {
		name    string
		app     uint
		project *uint
		want    int
	}{
		{"bound to a project, its member App", alphaApp, &alpha, http.StatusOK},
		{"bound to a project, another project's member App", betaApp, &alpha, http.StatusUnauthorized},
		{"bound to a project, a standalone App", h.app.ID, &alpha, http.StatusUnauthorized},
		{"bound to a project, an agent's member App there", alphaAgent, &alpha, http.StatusUnauthorized},
		{"bound to a project, an agent App there", alphaUserAgent, &alpha, http.StatusUnauthorized},
		{"bound to no project, a member App", alphaApp, nil, http.StatusUnauthorized},
		{"bound to no project, a standalone App", h.app.ID, nil, http.StatusOK},
	} {
		resp, body := h.post(path, failoverChatBody, signInBearer(token(c.app, c.project))...)
		assert.Equal(t, c.want, resp.StatusCode, "%s: %s", c.name, body)
	}
}

// zcgh: a sign-in token on an agent's App gets one answer however the
// gateway learns it may not be used. Held by the gateway, with the agent
// known from the App's kind or from the gateway's registry
// (AuthHooks.AgentApp), it is refused for its App; refused by the hub, the
// gateway never holds it. Each is the 401 an unknown bearer token gets, so
// the client signs in again, and a new sign-in cannot bind an agent's App.
func TestSignInToken_RefusedOnAnAgentApp(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	require.NoError(t, models.EnsureSignInClients(h.db))
	n := 0
	token := func() string {
		n++
		raw := fmt.Sprintf("%s%064x", services.AccessTokenPrefix, n)
		appID := h.app.ID
		require.NoError(t, h.db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: models.SignInClientID(models.AgentTypeClaudeCode),
			UserID: h.app.UserID, Scope: oauthscope.LLM, ExpiresAt: time.Now().Add(time.Hour), AppID: &appID,
			SignInBinding: models.SignInBinding{AgentType: models.AgentTypeClaudeCode}}).Error)
		return raw
	}
	const path = "/llm/call/primary/v1/chat/completions"
	answer := func(raw string) (int, string, string) {
		resp, body := h.post(path, failoverChatBody, signInBearer(raw)...)
		return resp.StatusCode, strings.TrimSpace(string(body)), resp.Header.Get("WWW-Authenticate")
	}

	// Not an agent's App: served.
	code, body, _ := answer(token())
	require.Equal(t, http.StatusOK, code, body)

	wantCode, wantBody, wantChallenge := answer(fmt.Sprintf("%s%064x", services.AccessTokenPrefix, 999)) // the hub refused it
	require.Equal(t, http.StatusUnauthorized, wantCode)
	require.Equal(t, `{"status":401,"message":"Invalid or expired bearer token"}`, wantBody)
	require.NotEmpty(t, wantChallenge)

	// The gateway's registry says agent (a Microgateway's App has no kind).
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{AgentApp: func(id uint) bool { return id == h.app.ID }})
	code, body, challenge := answer(token())
	assert.Equal(t, wantCode, code)
	assert.Equal(t, wantBody, body, "registry")
	assert.Equal(t, wantChallenge, challenge)
	h.proxy.credValidator.SetAuthHooks(nil)

	// The App's own kind says agent.
	require.NoError(t, h.db.Exec("UPDATE apps SET kind = ?, owner_type = ?, agent_status = ? WHERE id = ?",
		models.AppKindAgent, models.AppOwnerUser, models.AgentStatusActive, h.app.ID).Error)
	code, body, challenge = answer(token())
	assert.Equal(t, wantCode, code)
	assert.Equal(t, wantBody, body, "kind")
	assert.Equal(t, wantChallenge, challenge)
}
