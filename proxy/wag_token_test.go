package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var wagBinding = models.AccessTokenBinding{IssuerID: 4, TenantID: "acme", ClientID: "agent-1"}

// storedWAGIdentity is AccessToken.Identity of a WAG's token.
func storedWAGIdentity(t *testing.T, actor *authidentity.Principal, binding *models.AccessTokenBinding) string {
	t.Helper()
	b, err := json.Marshal(models.AccessTokenIdentity{Actor: actor, Binding: binding})
	require.NoError(t, err)
	return string(b)
}

func wagActor() *authidentity.Principal {
	return &authidentity.Principal{Issuer: "https://idp.example", ID: "agent-1", Verification: authidentity.VerificationVerified}
}

// mintWAGToken stores a token issued for a WAG (TAS-154) for app, as Studio
// issues them; change alters it first.
func mintWAGToken(t *testing.T, db *gorm.DB, app *models.App, change func(*models.AccessToken)) string {
	t.Helper()
	client := models.OAuthClient{ClientID: services.WAGClientID(wagBinding.IssuerID), ClientSecret: "x", ClientName: "WAG issuer"}
	require.NoError(t, db.Where("client_id = ?", client.ClientID).FirstOrCreate(&client).Error)
	raw, err := services.GenerateSecureRandomString(32)
	require.NoError(t, err)
	raw = services.AccessTokenPrefix + raw
	at := &models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: client.ClientID, UserID: app.UserID, AppID: &app.ID,
		Scope: oauthscope.LLM, ExpiresAt: time.Now().Add(time.Hour), Grant: models.AccessTokenGrantWAG,
		Identity: storedWAGIdentity(t, wagActor(), &wagBinding)}
	if change != nil {
		change(at)
	}
	require.NoError(t, db.Create(at).Error)
	return raw
}

// boundTo is an AuthHooks.TokenClientApp with wagBinding bound to appID.
func boundTo(appID uint) func(uint, string, string) (uint, bool, error) {
	return func(issuerID uint, tenantID, clientID string) (uint, bool, error) {
		if (models.AccessTokenBinding{IssuerID: issuerID, TenantID: tenantID, ClientID: clientID}) != wagBinding {
			return 0, false, nil
		}
		return appID, true, nil
	}
}

const wagLLMPath = "/llm/call/primary/v1/chat/completions"

// A Microgateway serves a WAG's token on the LLM routes of its App. The agent
// is the verified actor; there is no subject and no user, and the assurance is
// jwt. The App's owner, whom the token names for bookkeeping, is not put on
// the request.
func TestWAGToken_ServedOnLLMRoutesByTheMicrogateway(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	ids := make(chan AuthIdentity, 16)
	users := make(chan any, 16)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenClientApp: boundTo(h.app.ID),
		PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
			ids <- *AuthIdentityFromContext(r.Context())
			users <- r.Context().Value("user")
			return false
		}})
	token := mintWAGToken(t, h.db, h.app, nil)

	unified := strings.Replace(failoverChatBody, `"model":"gpt-4o"`, `"model":"primary/gpt-4o"`, 1)
	routes := []struct{ path, body string }{
		{wagLLMPath, failoverChatBody},
		{"/llm/rest/primary/v1/chat/completions", failoverChatBody},
		{"/ai/primary/v1/chat/completions", failoverChatBody},
		{"/v1/chat/completions", unified},
	}
	for _, rt := range routes {
		resp, body := h.post(rt.path, rt.body, signInBearer(token)...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", rt.path, body)
		id := <-ids
		assert.Nil(t, <-users, "%s: the App's owner is not the request's user", rt.path)
		assert.Equal(t, AuthMethodOAuth, id.Method)
		assert.Equal(t, wagActor(), id.Actor, rt.path)
		assert.Nil(t, id.Subject, rt.path)
		assert.Zero(t, id.UserID, rt.path)
		assert.False(t, id.Delegated, rt.path)
		assert.Equal(t, h.app.ID, id.AppID)
		assert.Equal(t, authidentity.AssuranceJWT, id.Assurance(), rt.path)
		for len(ids) > 0 { // the inner hop of the /ai/ loopback
			assert.Equal(t, wagActor(), (<-ids).Actor)
			assert.Nil(t, <-users)
		}
	}
	resp, body := h.getWith("/v1/models", signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), `"primary/`)

	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = nil
		return h.db.Where("app_id = ?", h.app.ID).Find(&recs).Error == nil && len(recs) >= len(routes)
	}, 5*time.Second, 50*time.Millisecond)
	for _, rec := range recs {
		assert.Equal(t, "agent-1", rec.ActingAgent)
		assert.Empty(t, rec.OnBehalfOf)
		assert.Nil(t, rec.IdentityUserID)
		assert.Equal(t, "https://idp.example", rec.ActingAgentIssuer)
		assert.Equal(t, string(authidentity.AssuranceJWT), rec.Assurance)
		assert.Equal(t, h.app.UserID, rec.UserID, "the App's owner, as for every App")
	}
}

// The streaming and Anthropic routes authenticate a WAG's token like the
// others: the post-auth hook runs as the agent's App. It blocks, so the test
// vendor need not stream or speak Anthropic.
func TestWAGToken_StreamAndAnthropicRoutes(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	apps := make(chan uint, 4)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenClientApp: boundTo(h.app.ID),
		PostAuth: func(w http.ResponseWriter, r *http.Request, appID uint) bool {
			assert.Equal(t, wagActor(), AuthIdentityFromContext(r.Context()).Actor)
			apps <- appID
			w.WriteHeader(http.StatusPaymentRequired)
			return true
		}})
	token := mintWAGToken(t, h.db, h.app, nil)
	for _, path := range []string{"/llm/stream/primary/v1/chat/completions", "/anthropic/primary/v1/messages"} {
		resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
		require.Equal(t, http.StatusPaymentRequired, resp.StatusCode, "%s: %s", path, body)
		assert.Equal(t, h.app.ID, <-apps, path)
	}
}

// What a Microgateway refuses on an LLM route: a token whose binding is
// missing, switched off or leads to another App, whose stored identity is not
// complete, or that has a sign-in binding. Each is a 401 a client may retry
// with a new token; a binding table that cannot say is a retryable 503.
func TestWAGToken_LLMRouteRefusals(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	cv := h.proxy.credValidator
	cv.signInTokensOnLLMRoutes = true
	bound := &AuthHooks{TokenClientApp: boundTo(h.app.ID)}
	answers := func(appID uint, ok bool, err error) *AuthHooks {
		return &AuthHooks{TokenClientApp: func(uint, string, string) (uint, bool, error) { return appID, ok, err }}
	}
	identity := func(s string) func(*models.AccessToken) {
		return func(at *models.AccessToken) { at.Identity = s }
	}
	declared := wagActor()
	declared.Verification = authidentity.VerificationDeclared

	for name, tc := range map[string]struct {
		hooks  *AuthHooks
		change func(*models.AccessToken)
		status int
	}{
		"control":                    {bound, nil, http.StatusOK},
		"binding missing or off":     {answers(h.app.ID, false, nil), nil, http.StatusUnauthorized},
		"bound to another App":       {answers(h.app.ID+1, true, nil), nil, http.StatusUnauthorized},
		"no hook":                    {&AuthHooks{}, nil, http.StatusUnauthorized},
		"no hooks":                   {nil, nil, http.StatusUnauthorized},
		"table too old":              {answers(0, false, fmt.Errorf("%w: too old", services.ErrCredentialCheckUnavailable)), nil, http.StatusServiceUnavailable},
		"identity does not decode":   {bound, identity("{"), http.StatusUnauthorized},
		"no identity":                {bound, identity(""), http.StatusUnauthorized},
		"no binding in the identity": {bound, identity(storedWAGIdentity(t, wagActor(), nil)), http.StatusUnauthorized},
		"no actor in the identity":   {bound, identity(storedWAGIdentity(t, nil, &wagBinding)), http.StatusUnauthorized},
		"actor that is not verified": {bound, identity(storedWAGIdentity(t, declared, &wagBinding)), http.StatusUnauthorized},
		"with a sign-in binding":     {bound, func(at *models.AccessToken) { at.AgentType = models.AgentTypeClaudeCode }, http.StatusUnauthorized},
		"without the llm scope":      {bound, func(at *models.AccessToken) { at.Scope = oauthscope.MCP }, http.StatusUnauthorized},
		"without an App":             {bound, func(at *models.AccessToken) { at.AppID = nil }, http.StatusUnauthorized},
		"a grant that is not known":  {bound, func(at *models.AccessToken) { at.Grant = "future" }, http.StatusUnauthorized},
		"expired":                    {bound, func(at *models.AccessToken) { at.ExpiresAt = time.Now().Add(-time.Second) }, http.StatusUnauthorized},
	} {
		before := len(h.primaryVendor.calls())
		cv.SetAuthHooks(tc.hooks)
		resp, body := h.post(wagLLMPath, failoverChatBody, signInBearer(mintWAGToken(t, h.db, h.app, tc.change))...)
		assert.Equal(t, tc.status, resp.StatusCode, "%s: %s", name, body)
		if tc.status != http.StatusOK {
			assert.Len(t, h.primaryVendor.calls(), before, "%s: the vendor is not called", name)
		}
		if tc.status == http.StatusServiceUnavailable {
			assert.NotEmpty(t, resp.Header.Get("Retry-After"), name)
		}
	}

	cv.SetAuthHooks(bound)
	token := mintWAGToken(t, h.db, h.app, nil)
	resp, body := h.post("/llm/call/fallback/v1/chat/completions", failoverChatBody, signInBearer(token)...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "an LLM the App does not hold: %s", body)
	resp, body = h.post("/datasource/some-ds", `{}`, signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a datasource: %s", body)
	for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
		resp, body = h.send(req[0], req[1], claudeBody("claude-opus-5-5"), signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a sign-in path, %s: %s", req[1], body)
	}

	// A switched off agent: a 401, not the App's own 403, so that the agent
	// asks for a new token and is told why there.
	require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).Update("is_active", false).Error)
	cv.SetAuthHooks(answers(h.app.ID, false, nil))
	resp, body = h.post(wagLLMPath, failoverChatBody, signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "switched off: %s", body)
}

// Studio's embedded gateway refuses a WAG's token on LLM routes, also with a
// hook that would accept it.
func TestWAGToken_RefusedByTheEmbeddedGateway(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenClientApp: boundTo(h.app.ID)})
	token := mintWAGToken(t, h.db, h.app, nil)
	for _, path := range []string{wagLLMPath, "/llm/rest/primary/v1/chat/completions", "/llm/stream/primary/v1/chat/completions",
		"/ai/primary/v1/chat/completions", "/anthropic/primary/v1/messages"} {
		resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", path, body)
	}
	resp, body := h.getWith("/v1/models", signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s", body)
	assert.Empty(t, h.primaryVendor.calls())
}

// An endpoint with auth plugins, and one with token auth that takes no App
// keys, refuse a WAG's token on every LLM route form.
func TestWAGToken_RefusedWhereAnotherMethodAuthenticates(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token := mintWAGToken(t, h.db, h.app, nil)
	plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
	tokenAuth := func(outcome TokenAuthOutcome) *AuthHooks {
		return &AuthHooks{TokenClientApp: boundTo(h.app.ID), TokenAuth: func(*http.Request, AuthTarget, string) TokenAuthResult {
			return TokenAuthResult{Outcome: outcome}
		}}
	}
	for name, tc := range map[string]struct {
		hooks  *AuthHooks
		status int
	}{
		"auth plugins": {&AuthHooks{TokenClientApp: boundTo(h.app.ID), CustomAuth: plugins.hook,
			AuthPluginsAttached: func(AuthTarget) (bool, error) { return true, nil }}, http.StatusUnauthorized},
		"token auth only":         {tokenAuth(TokenAuthRefused), http.StatusUnauthorized},
		"token auth and App keys": {tokenAuth(TokenAuthAppKeys), http.StatusOK},
	} {
		h.proxy.credValidator.SetAuthHooks(tc.hooks)
		for _, path := range []string{wagLLMPath, "/llm/rest/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
			resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
			assert.Equal(t, tc.status, resp.StatusCode, "%s, %s: %s", name, path, body)
		}
	}
	assert.Zero(t, plugins.callCount(), "the plugins are never handed the token")
}

// A WAG's token is refused on a tool's REST route and each of its MCP
// transports, even with the mcp scope, for a tool its App holds and whose
// owner is the token's user: on a Microgateway and on Studio's embedded
// gateway. An MCP token of the same App and user is served.
func TestWAGToken_RefusedOnToolRoutes(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	mcp := f.mintOAuthToken(t, "mcp-control", f.userA.ID, &f.appA.ID, oauthscope.MCP)
	both := oauthscope.MCP + " " + oauthscope.LLM
	tokens := map[string]string{
		"llm":       mintWAGToken(t, db, f.appA, nil),
		"mcp + llm": mintWAGToken(t, db, f.appA, func(at *models.AccessToken) { at.Scope = both }),
	}
	tool := "/tools/" + f.toolA.Slug
	for _, edge := range []bool{true, false} {
		f.proxy.credValidator.signInTokensOnLLMRoutes = edge
		f.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenClientApp: boundTo(f.appA.ID)})
		require.NotEmpty(t, mcpInitialize(t, f.handler, f.toolA.Slug, mcp), "control")
		for scope, token := range tokens {
			for _, rt := range [][2]string{{"POST", tool + "/mcp"}, {"GET", tool + "/mcp/sse"}, {"POST", tool + "/mcp/message"}, {"POST", tool}, {"GET", tool}} {
				req := httptest.NewRequest(rt[0], rt[1], strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+token)
				rr := httptest.NewRecorder()
				f.handler.ServeHTTP(rr, req)
				assert.Equal(t, http.StatusUnauthorized, rr.Code, "microgateway %t, scope %s, %s %s: %s", edge, scope, rt[0], rt[1], rr.Body)
			}
		}
	}
}
