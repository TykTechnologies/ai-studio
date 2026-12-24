package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// fakeTokenAuth is AuthHooks.TokenAuth for tests: endpoints with token auth
// on, by target kind and slug, and what each Authorization value gets.
type fakeTokenAuth struct {
	mu      sync.Mutex
	on      map[string]bool // kind/slug
	results map[string]TokenAuthResult
	appKeys bool // allow_app_keys
	calls   []AuthTarget
}

func newFakeTokenAuth() *fakeTokenAuth {
	return &fakeTokenAuth{on: map[string]bool{}, results: map[string]TokenAuthResult{}}
}

func (f *fakeTokenAuth) enable(kind, slug string) *fakeTokenAuth {
	f.on[kind+"/"+slug] = true
	return f
}

func (f *fakeTokenAuth) accept(token string, appID uint) {
	f.results["Bearer "+token] = TokenAuthResult{Outcome: TokenAuthAccepted, AppID: appID, IssuerSlug: "idp",
		TenantID: "tenant-1", ClientID: "client-1", Subject: "alice@example.com", Actor: "agent-7",
		Identity: &authidentity.IdentityContext{
			Subject: &authidentity.Principal{ID: "alice@example.com", Verification: authidentity.VerificationVerified},
			Actor:   &authidentity.Principal{ID: "agent-7", Verification: authidentity.VerificationVerified},
			Client:  &authidentity.Client{ID: "client-1"},
		}}
}

func (f *fakeTokenAuth) hook(r *http.Request, target AuthTarget, authorization string) TokenAuthResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.on[target.Kind+"/"+target.Slug] {
		return TokenAuthResult{Outcome: TokenAuthOff}
	}
	f.calls = append(f.calls, target)
	if res, ok := f.results[authorization]; ok {
		return res
	}
	if f.appKeys && !tokenauth.LooksLikeJWT(authorization) {
		return TokenAuthResult{Outcome: TokenAuthAppKeys}
	}
	return TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonUnknownIssuer}
}

func (f *fakeTokenAuth) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// A token for a bound client reaches the LLM on every route; app keys and
// unknown tokens are refused with a 401 that says nothing more.
func TestTokenAuth_LLMRoutes(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	for _, path := range []string{
		"/llm/call/primary/v1/chat/completions",
		"/llm/rest/primary/v1/chat/completions",
		"/ai/primary/v1/chat/completions",
	} {
		resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer idp-token")
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s body: %s", path, body)

		resp, body = h.post(path, failoverChatBody, "Authorization", "Bearer "+h.apiKey)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: an app key is refused; body: %s", path, body)
		assert.Equal(t, `{"status":401,"message":"invalid credential"}`, strings.TrimSpace(string(body)), "no detail")
	}
	body := `{"model":"primary/gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, respBody := h.post("/v1/chat/completions", body, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusOK, resp.StatusCode, "unified /v1; body: %s", respBody)

	// Missing credential: refused, not passed to app keys.
	resp, respBody = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", respBody)
}

// Each refusal is counted by reason and issuer.
func TestTokenAuth_RefusalMetric(t *testing.T) {
	metrics.Init()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.results["Bearer expired"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonExpired, IssuerSlug: "metric-idp"}
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	before := scrapeMetric(t, "aistudio_token_auth_refusals_total", "reason", "expired", "issuer", "metric-idp")
	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer expired")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)
	assert.NotContains(t, string(body), "expired")
	assert.Equal(t, 1.0, scrapeMetric(t, "aistudio_token_auth_refusals_total", "reason", "expired", "issuer", "metric-idp")-before)

	// So is a refused JWT-SVID, which has an identity error code to answer.
	tokens.results["Bearer svid"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonUntrustedDomain,
		Err: authidentity.NewError(authidentity.ErrInvalidToken, "untrusted")}
	reason := string(tokenauth.ReasonUntrustedDomain)
	before = scrapeMetric(t, "aistudio_token_auth_refusals_total", "reason", reason)
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer svid")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)
	assert.Contains(t, string(body), authidentity.ErrInvalidToken)
	assert.NotContains(t, string(body), "untrusted")
	assert.Equal(t, 1.0, scrapeMetric(t, "aistudio_token_auth_refusals_total", "reason", reason)-before)
	assert.Empty(t, h.primaryVendor.calls())
}

// A token acting as its user that the gateway cannot check right now is a
// retryable 503, not a 401; one it cannot serve at all is its 403 code
// (TAS-84 znqr.313). Neither reaches the vendor or counts as a refused token;
// one that cannot be checked for want of its issuer's keys does, by its reason.
func TestTokenAuth_UserTokensUnavailable(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.results["Bearer stale"] = TokenAuthResult{Outcome: TokenAuthRefused, Err: fmt.Errorf("user token: %w: stale list", services.ErrCredentialCheckUnavailable)}
	tokens.results["Bearer on-demand"] = TokenAuthResult{Outcome: TokenAuthRefused, Err: projects.ErrUserTokensUnavailable}
	tokens.results["Bearer no-keys"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonJWKSUnavailable, IssuerSlug: "keyless", Err: services.ErrCredentialCheckUnavailable}
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	noKeys := func() float64 { return scrapeMetric(t, "aistudio_token_auth_refusals_total", "issuer", "keyless") }
	before := noKeys()
	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer no-keys")
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	assert.Contains(t, string(body), "credential_check_unavailable")
	assert.Equal(t, 1.0, noKeys()-before)

	for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer stale")
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s body: %s", path, body)
		assert.NotEmpty(t, resp.Header.Get("Retry-After"), path)
		assert.Contains(t, string(body), "credential_check_unavailable", path)
		assert.NotContains(t, string(body), "stale list", "the detail is for the log")

		resp, body = h.post(path, failoverChatBody, "Authorization", "Bearer on-demand")
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s body: %s", path, body)
		assert.Empty(t, resp.Header.Get("Retry-After"), path)
		assert.Contains(t, string(body), `"code":"user_tokens_unavailable"`, path)
		assert.Contains(t, string(body), "EDGE_CREDENTIAL_SYNC=full", path)
	}
	assert.Empty(t, h.primaryVendor.calls())
}

// The identity recorded: method token, the subject as on_behalf_of, the
// actor as acting_agent, through both hops of the /ai/ loopback.
func TestTokenAuth_Identity(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	var postAuth *AuthIdentity
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook, PostAuth: func(w http.ResponseWriter, r *http.Request, appID uint) bool {
		postAuth = AuthIdentityFromContext(r.Context())
		return false
	}})

	var got *AuthIdentity
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = AuthIdentityFromContext(r.Context()) })
	req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header.Set("Authorization", "Bearer idp-token")
	h.proxy.credValidator.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, got)
	assert.Equal(t, AuthIdentity{
		IdentityContext: authidentity.IdentityContext{
			AppID:          h.app.ID,
			CredentialType: authidentity.CredentialJWT,
			Subject:        &authidentity.Principal{ID: "alice@example.com", Verification: authidentity.VerificationVerified},
			Actor:          &authidentity.Principal{ID: "agent-7", Verification: authidentity.VerificationVerified},
			Client:         &authidentity.Client{ID: "client-1"},
		},
		Method: AuthMethodToken,
		Claims: map[string]string{
			"auth_actor": "agent-7", ClaimTokenIssuer: "idp", ClaimTokenClientID: "client-1", ClaimTokenTenantID: "tenant-1",
		},
	}, *got)
	assert.Equal(t, authidentity.AssuranceDelegated, got.Assurance())
	assert.Equal(t, got, postAuth, "the post-auth hook sees the same identity")
	assert.Equal(t, "alice@example.com", got.OnBehalfOf())
	assert.Equal(t, "agent-7", got.ActingAgent())

	before := tokens.callCount()
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	waitForProxyLog(t, h.db, h.app.ID, http.StatusOK)
	logs := h.proxyLogs()
	require.NotEmpty(t, logs)
	for _, l := range logs {
		assert.Equal(t, "alice@example.com", l.OnBehalfOf)
		assert.Equal(t, "agent-7", l.ActingAgent)
	}
	assert.Equal(t, before+1, tokens.callCount(), "the inner hop takes the outer hop's identity")
}

// Token auth decides before auth plugins: with both on an endpoint, the
// plugin is not asked, whether the token is accepted or refused.
func TestTokenAuth_BeforeAuthPlugins(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
	plugins.accept["plugin-token"] = h.app.ID
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook, CustomAuth: plugins.hook})

	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer plugin-token")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)
	assert.Zero(t, plugins.callCount(), "the plugin is not consulted")
}

// allow_app_keys: an app key reaches the app-key path; a JWT still goes
// through token auth.
func TestTokenAuth_AllowAppKeys(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.appKeys = true
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	resp, body = h.post("/ai/primary/v1/chat/completions", failoverChatBody, "Authorization", h.apiKey)
	require.Equal(t, http.StatusOK, resp.StatusCode, "API-key header path; body: %s", body)

	jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig"
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+jwt)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a JWT is not tried as an app key; body: %s", body)
}

// A token authenticates; the App its client is bound to must hold the
// endpoint, exist and be active.
func TestTokenAuth_AppIsStillAuthorised(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary").enable(AuthTargetLLM, "fallback")
	tokens.accept("idp-token", h.app.ID)
	tokens.accept("missing-app", 99999)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	resp, body := h.post("/llm/call/fallback/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusForbidden, resp.StatusCode, "the App does not hold the LLM, as for app keys; body: %s", body)
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer missing-app")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)

	require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).Update("is_active", false).Error)
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "an inactive App (app_inactive); body: %s", body)
	assert.Empty(t, h.fallbackVendor.calls())
}

// An accepted token whose App cannot be read (a database failure) is not
// refused: the gateway answers 503, and 401 stays for refusals.
func TestTokenAuth_AppUnreadableIs503(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	var failing atomic.Bool
	require.NoError(t, h.db.Callback().Query().Before("gorm:query").Register("test:apps_unreadable", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*models.App); ok && failing.Load() {
			_ = db.AddError(errors.New("database is unavailable"))
		}
	}))

	failing.Store(true)
	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	assert.Contains(t, string(body), TokenAuthAppUnreadableMessage)
	assert.NotContains(t, string(body), "database", "no detail")
	assert.Empty(t, h.primaryVendor.calls())

	failing.Store(false)
	resp, body = h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
}

// Token auth that cannot run on this gateway refuses with a 503, never
// serving app keys.
func TestTokenAuth_Unavailable(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: func(*http.Request, AuthTarget, string) TokenAuthResult {
		return TokenAuthResult{Outcome: TokenAuthUnavailable, Err: errors.New("no validator")}
	}})
	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	assert.Empty(t, h.primaryVendor.calls())
}

// Studio's embedded gateway does not run token auth: an endpoint with it on
// answers 503; others keep app keys.
func TestTokenAuth_EmbeddedGatewayRefuses(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.service = h.service // reads the settings from the database
	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusOK, resp.StatusCode, "no token auth anywhere; body: %s", body)

	require.NoError(t, models.SaveEndpointTokenAuth(h.db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: h.primary.ID, Enabled: true}))
	require.Eventually(t, func() bool {
		resp, _ := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 5*time.Second, 100*time.Millisecond, "within the cache's TTL")
	resp, body = h.post("/ai/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	assert.Contains(t, string(body), "unavailable")
}

// unreadableTokenAuth is a service that cannot read the token auth settings.
type unreadableTokenAuth struct{ *services.Service }

func (unreadableTokenAuth) EndpointsWithTokenAuth(context.Context) (map[string]bool, error) {
	return nil, errors.New("the database does not answer")
}

// When the settings cannot be read, the embedded gateway refuses the request:
// the endpoint may have token auth on. The log says that they could not be
// read, not that token auth is on.
func TestTokenAuth_EmbeddedGatewayUnreadableSettings(t *testing.T) {
	requireSerial(t) // replaces the global logger
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), nil)
	h.proxy.credValidator.service = unreadableTokenAuth{h.service}
	logged := &lockedBuffer{}
	prev := log.Logger
	log.Logger = zerolog.New(logged)
	t.Cleanup(func() { log.Logger = prev })

	resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	assert.Empty(t, h.primaryVendor.calls())
	assert.Contains(t, logged.String(), "token auth settings could not be read")
	assert.Contains(t, logged.String(), "the database does not answer")
	assert.NotContains(t, logged.String(), "Token auth is on for this endpoint")
}

// The body is never read for token auth, so a body over the 4 MiB plugin
// limit authenticates.
func TestTokenAuth_LargeBody(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	big := `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("a", 6<<20) + `"}]}`
	resp, body := h.post("/llm/call/primary/v1/chat/completions", big, "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %.200s", body)
	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Greater(t, len(calls[0].Body), 6<<20, "the vendor got the whole body")
}

// Every endpoint kind reaches the hook with its target.
func TestTokenAuth_Targets(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	ds := &models.Datasource{Name: "Docs", Active: true}
	require.NoError(t, h.db.Create(ds).Error)
	require.NoError(t, h.db.Model(h.app).Association("Datasources").Append(ds))
	require.NoError(t, h.proxy.loadResources())
	h.proxy.SetRouteResolver(&fakeRouteLookup{refs: map[string]RouterRef{
		"smart":    {Kind: RouterKindModel, ID: 7, Slug: "smart"},
		"semantic": {Kind: RouterKindSemantic, ID: 8, Slug: "semantic"},
	}})
	tokens := newFakeTokenAuth().enable(AuthTargetDatasource, "docs").enable(AuthTargetModelRouter, "smart").enable(AuthTargetSemanticRouter, "semantic")
	tokens.accept("idp-token", h.app.ID)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	// The datasource handler rejects the non-JSON body: auth let it through.
	resp, body := h.post("/datasource/docs", "not json", "Authorization", "Bearer idp-token")
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "body: %s", body)
	resp, body = h.post("/datasource/docs", "not json", "Authorization", "Bearer "+h.apiKey)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)

	for _, path := range []string{"/ai/smart/v1/chat/completions", "/ai/semantic/v1/chat/completions"} {
		resp, body = h.post(path, failoverChatBody, "Authorization", "Bearer "+h.apiKey)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: body: %s", path, body)
	}
	assert.Contains(t, tokens.calls, AuthTarget{Kind: AuthTargetDatasource, ID: ds.ID, Slug: "docs"})
	assert.Contains(t, tokens.calls, AuthTarget{Kind: AuthTargetModelRouter, ID: 7, Slug: "smart"})
	assert.Contains(t, tokens.calls, AuthTarget{Kind: AuthTargetSemanticRouter, ID: 8, Slug: "semantic"})
}

// A tool's REST route and MCP transports go through token auth.
func TestTokenAuth_Tool(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)

	tokens := newFakeTokenAuth().enable(AuthTargetTool, f.toolA.Slug)
	tokens.accept("token-a", f.appA.ID)
	tokens.accept("token-b", f.appB.ID)
	f.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	t.Cleanup(func() { f.proxy.credValidator.SetAuthHooks(nil) })

	serve := func(req *http.Request) int {
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, req)
		return rr.Code
	}
	require.NotEqual(t, http.StatusUnauthorized, serve(mcpRequest(t, f.toolA.Slug, "token-a", initializePayloadForTest())))
	require.Equal(t, http.StatusUnauthorized, serve(mcpRequest(t, f.toolA.Slug, f.appA.Credential.Secret, initializePayloadForTest())), "the app key is refused")
	require.Equal(t, http.StatusUnauthorized, serve(mcpRequest(t, f.toolA.Slug, "token-b", initializePayloadForTest())), "an App without the tool")
	require.NotEqual(t, http.StatusUnauthorized, serve(mcpRequest(t, f.toolB.Slug, f.appB.Credential.Secret, initializePayloadForTest())), "another tool keeps app keys")
}

// The App check every token-serving path shares (the proxy and the
// Microgateway's plugin endpoints). (Visor on #1272)
func TestTokenAuthAppCheck(t *testing.T) {
	readErr := errors.New("db down")
	for _, tc := range []struct {
		name          string
		found, active bool
		err           error
		reason        tokenauth.Reason
		unavailable   bool
	}{
		{"found and active", true, true, nil, "", false},
		{"inactive", true, false, nil, tokenauth.ReasonAppInactive, false},
		{"missing", false, false, nil, tokenauth.ReasonUnknownClient, false},
		{"unreadable", false, false, readErr, "", true},
		{"found despite an error (a cached copy)", true, true, readErr, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, unavailable := TokenAuthAppCheck(tc.found, tc.active, tc.err)
			assert.Equal(t, tc.reason, reason)
			assert.Equal(t, tc.unavailable, unavailable)
		})
	}
}

// What GetAppByID returns, judged: no App and no error is a missing App
// (401), never a nil dereference. (Visor on #1272)
func TestTokenAuthAppResult(t *testing.T) {
	for _, tc := range []struct {
		name        string
		app         *models.App
		err         error
		reason      tokenauth.Reason
		unavailable bool
	}{
		{"active", &models.App{IsActive: true}, nil, "", false},
		{"inactive", &models.App{}, nil, tokenauth.ReasonAppInactive, false},
		{"not found", nil, gorm.ErrRecordNotFound, tokenauth.ReasonUnknownClient, false},
		{"no App, no error", nil, nil, tokenauth.ReasonUnknownClient, false},
		{"unreadable", nil, errors.New("db down"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, unavailable := tokenAuthAppResult(tc.app, tc.err)
			assert.Equal(t, tc.reason, reason)
			assert.Equal(t, tc.unavailable, unavailable)
		})
	}
}

// A token that cannot be checked for want of its issuer's keys has the reason
// on the auth span too.
func TestTokenAuth_SpanWithoutKeys(t *testing.T) {
	rec := withSpanRecorder(t)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	h := phaseHarness(t, &AuthHooks{TokenAuth: tokens.hook})
	tokens.results["Bearer no-keys"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonJWKSUnavailable, IssuerSlug: "span-idp", Err: services.ErrCredentialCheckUnavailable}

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound, "Authorization", "Bearer no-keys")
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "body: %s", body)
	auth := phaseSpans(t, rec, spanRequest)[spanAuth]
	require.NotNil(t, auth)
	assert.Equal(t, "span-idp", phaseAttr(auth, attrAuthIssuer))
	assert.Equal(t, string(tokenauth.ReasonJWKSUnavailable), phaseAttr(auth, attrAuthReason))
}

// The auth span carries method=token, the issuer slug and, on a refusal,
// the reason; the edge log carries the reason code but never the token
// (TAS-51 ddge.5: auth span attributes; criterion 2 reason in the log).
func TestTokenAuth_SpanAndRefusalLog(t *testing.T) {
	rec := withSpanRecorder(t)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	h := phaseHarness(t, &AuthHooks{TokenAuth: tokens.hook})
	tokens.results["Bearer expired-token-value"] = TokenAuthResult{Outcome: TokenAuthRefused, Reason: tokenauth.ReasonExpired, IssuerSlug: "span-idp"}

	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound, "Authorization", "Bearer expired-token-value")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "body: %s", body)
	assert.NotContains(t, string(body), "expired", "no detail to the client")

	auth := phaseSpans(t, rec, spanRequest)[spanAuth]
	require.NotNil(t, auth)
	assert.Equal(t, AuthMethodToken, phaseAttr(auth, attrAuthMethod))
	assert.Equal(t, "span-idp", phaseAttr(auth, attrAuthIssuer))
	assert.Equal(t, string(tokenauth.ReasonExpired), phaseAttr(auth, attrAuthReason))

	out := buf.String()
	assert.Contains(t, out, `"reason":"expired"`)
	assert.Contains(t, out, `"issuer":"span-idp"`)
	assert.NotContains(t, out, "expired-token-value", "the token is never logged")
}

// A JWT-SVID (R10) is attested all the way: the validator's credential type
// reaches the endpoint's minimum assurance, the Agent's SPIFFE binding, the
// /ai/ loopback's inner hop and the usage record. A token of an issuer does
// not meet that minimum, nor does a result that names no type.
func TestTokenAuth_JWTSVIDIsAttestedEndToEnd(t *testing.T) {
	checkEnforcer(t)
	const spiffeID = "spiffe://example.org/bot"
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	llm, ok := h.proxy.GetLLM("primary")
	require.True(t, ok)
	llm.MinAssurance = string(authidentity.AssuranceAttested)

	actor := &authidentity.Principal{Issuer: "spiffe://example.org", ID: spiffeID, Verification: authidentity.VerificationVerified}
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.accept("idp-token", h.app.ID)
	tokens.results["Bearer svid"] = TokenAuthResult{Outcome: TokenAuthAccepted, AppID: h.app.ID, Actor: spiffeID,
		Identity: &authidentity.IdentityContext{CredentialType: authidentity.CredentialSVIDJWT, Actor: actor}}
	tokens.results["Bearer untyped"] = TokenAuthResult{Outcome: TokenAuthAccepted, AppID: h.app.ID,
		Identity: &authidentity.IdentityContext{Actor: actor}}

	reg := agentregistry.New([]*pb.AgentAppConfig{{AppId: uint32(h.app.ID), Name: "bot", Status: models.AgentStatusActive,
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: spiffeID}}}})
	var mu sync.Mutex
	var seen []AuthIdentity
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook, ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
		agent, err := reg.Resolve(agentregistry.Request{Identity: &id.IdentityContext})
		if err != nil {
			return err
		}
		agentregistry.Apply(id, agent, r.Header)
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, *id)
		return nil
	}})

	for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		for _, token := range []string{"idp-token", "untyped"} {
			resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer "+token)
			require.Equal(t, http.StatusForbidden, resp.StatusCode, "%s with %s: %s", path, token, body)
		}
	}
	require.Empty(t, h.primaryVendor.calls())

	for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		mu.Lock()
		seen = nil
		mu.Unlock()
		require.NoError(t, h.db.Where("1 = 1").Delete(&models.LLMChatRecord{}).Error)
		resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer svid")
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)

		mu.Lock()
		require.NotEmpty(t, seen, path)
		for _, id := range seen {
			assert.Equal(t, authidentity.CredentialSVIDJWT, id.CredentialType, path)
			assert.Equal(t, authidentity.AssuranceAttested, id.Assurance(), path)
			assert.Equal(t, strconv.FormatUint(uint64(h.app.ID), 10), id.AgentID, path)
			assert.Nil(t, id.Subject, path)
		}
		mu.Unlock()

		rec, _ := h.recordedExchange()
		assert.Equal(t, string(authidentity.CredentialSVIDJWT), rec.CredentialType, path)
		assert.Equal(t, string(authidentity.AssuranceAttested), rec.Assurance, path)
		assert.Equal(t, spiffeID, rec.ActingAgent, path)
	}
}

// TAS-84 znqr.309: a refused JWT answers invalid_token, the same for every
// reason, with the resource metadata an MCP client looks for, and its span
// says why it was denied. A credential that is no JWT keeps its answer.
func TestTokenAuth_InvalidTokenAnswer(t *testing.T) {
	const sent = "Bearer eyJhbGciOiJSUzI1NiJ9.e30.c2ln" // a JWT
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), nil)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	refusal := func(reason tokenauth.Reason) TokenAuthResult {
		return TokenAuthResult{Outcome: TokenAuthRefused, Reason: reason, Err: errors.New("secret detail")}
	}
	const (
		path      = "/llm/rest/primary/v1/chat/completions"
		metadata  = "https://edge.example/.well-known/oauth-protected-resource"
		challenge = `Bearer realm="MCPResources", resource_metadata="` + metadata + `"`
	)
	prev := config.Get("").ProxyOAuthMetadataURL
	config.Get("").ProxyOAuthMetadataURL = metadata
	defer func() { config.Get("").ProxyOAuthMetadataURL = prev }()

	for name, res := range map[string]TokenAuthResult{
		"expired":       refusal(tokenauth.ReasonExpired),
		"bad signature": refusal(tokenauth.ReasonBadSignature),
		"no reason":     {Outcome: TokenAuthRefused},
		"JWT-SVID": {Outcome: TokenAuthRefused, Reason: tokenauth.ReasonUntrustedDomain,
			Err: authidentity.NewError(authidentity.ErrInvalidToken, "secret detail")},
		"App gone": {Outcome: TokenAuthAccepted, AppID: 987654},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := withSpanRecorder(t)
			tokens.results[sent] = res
			resp, body := h.post(path, failoverChatBody, "Authorization", sent)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.JSONEq(t, `{"status":401,"message":"invalid_token","error":"invalid_token"}`, string(body))
			assert.Equal(t, challenge+`, error="invalid_token"`, resp.Header.Get("WWW-Authenticate"))
			denied := false
			for _, s := range recorder.Ended() {
				got := identityAttrs(s.Attributes())
				denied = denied || got[identityspan.AttrDecision].AsString() == "deny" && got[identityspan.AttrDenyReason].AsString() == authidentity.ErrInvalidToken
			}
			assert.True(t, denied, "a span records the refusal")
		})
	}

	resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer "+h.apiKey)
	assert.JSONEq(t, `{"status":401,"message":"invalid credential"}`, string(body))
	assert.Equal(t, challenge, resp.Header.Get("WWW-Authenticate"))
}
