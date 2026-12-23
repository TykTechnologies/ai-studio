package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
)

// agentGrantsFixture is the delegation fixture with App 9 (every LLM, the
// router and datasource docs) and agent App 20 (LLM fast alone). The gateway
// resolves every request to agent 20.
func agentGrantsFixture(t *testing.T) (*delegationFixture, *appService) {
	f := newDelegationFixture(t)
	all := []models.LLM{*f.p.llms["fast"], *f.p.llms["big"], *f.p.llms["other"]}
	svc := &appService{entitlementsService: f.svc, apps: map[uint]*models.App{
		9:  {ID: 9, IsActive: true, LLMs: all, ModelRouters: []models.ModelRouter{{ID: 7, Slug: "smart"}}, Datasources: []models.Datasource{{ID: 5}}},
		20: {ID: 20, IsActive: true, LLMs: []models.LLM{*f.p.llms["fast"]}},
	}}
	f.cv.service = svc
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "fast").enable(AuthTargetLLM, "big").enable(AuthTargetDatasource, "docs")
	tokens.accept("app-token", 9)
	forUser := tokens.results["Bearer app-token"]
	forUser.ForUserID = 42
	tokens.results["Bearer for-user"] = forUser
	f.cv.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook, ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
		id.AgentID = "20"
		return nil
	}})
	return f, svc
}

func (f *delegationFixture) serve(path, token string, mark func(*http.Request)) (int, string) {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if mark != nil {
		mark(r)
	}
	w := httptest.NewRecorder()
	f.cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// znqr.307 case A: a token whose client is App 9's, with agent 20 as its
// actor, reaches what both hold and, made for a user, what the user may too.
func TestAgentGrants_ClientOfAnotherApp(t *testing.T) {
	f, svc := agentGrantsFixture(t)
	const fast, big, docs = "/llm/rest/fast/v1/chat/completions", "/llm/rest/big/v1/chat/completions", "/datasource/docs"

	code, body := f.serve(fast, "app-token", nil)
	assert.Equal(t, http.StatusTeapot, code, body)
	code, body = f.serve(big, "app-token", nil)
	assert.Equal(t, http.StatusForbidden, code, "App 9 holds big, its agent does not")
	assert.Contains(t, body, "not supported by your access rights", "as for an App without the grant")
	code, _ = f.serve(docs, "app-token", nil)
	assert.Equal(t, http.StatusForbidden, code)

	// The agent holds more than the App: the App's grants still bound it.
	svc.apps[20].LLMs = append(svc.apps[20].LLMs, *f.p.llms["big"])
	svc.apps[9].LLMs = svc.apps[9].LLMs[:1]
	code, _ = f.serve(big, "app-token", nil)
	assert.Equal(t, http.StatusForbidden, code)

	// For a user: all three.
	svc.apps[9].LLMs = append(svc.apps[9].LLMs, *f.p.llms["big"])
	f.entitle(&delegation.Entitlements{LLMs: []uint{2}})
	code, body = f.serve(big, "for-user", nil)
	assert.Equal(t, http.StatusTeapot, code, body)
	code, body = f.serve(fast, "for-user", nil)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, authidentity.ErrSubjectNotEntitled)
}

// The agent holds a router or failover origin for itself: the App's do not
// extend to it.
func TestAgentGrants_Inheritance(t *testing.T) {
	f, svc := agentGrantsFixture(t)
	viaRouter := func(r *http.Request) { markRouter(r, f.p) }
	const big = "/llm/rest/big/v1/chat/completions"

	code, _ := f.serve(big, "app-token", viaRouter)
	assert.Equal(t, http.StatusForbidden, code, "the App's router is not the agent's")
	svc.apps[20].ModelRouters = []models.ModelRouter{{ID: 7}}
	code, body := f.serve(big, "app-token", viaRouter)
	assert.Equal(t, http.StatusTeapot, code, body)
}

// Grants that cannot be read are a retryable 503, never the App's alone; an
// inactive agent App is refused.
func TestAgentGrants_FailsClosed(t *testing.T) {
	f, svc := agentGrantsFixture(t)
	const fast = "/llm/rest/fast/v1/chat/completions"

	agent := svc.apps[20]
	delete(svc.apps, 20)
	code, body := f.serve(fast, "app-token", nil)
	assert.Equal(t, http.StatusServiceUnavailable, code, body)

	svc.apps[20] = nil // read without an error
	code, body = f.serve(fast, "app-token", nil)
	assert.Equal(t, http.StatusServiceUnavailable, code, body)

	svc.apps[20] = agent
	agent.IsActive = false
	code, _ = f.serve(fast, "app-token", nil)
	assert.Equal(t, http.StatusForbidden, code)

	f.cv.authHooks.ResolveAgent = func(_ *http.Request, id *AuthIdentity) error { id.AgentID = "9"; return nil }
	delete(svc.apps, 20)
	code, body = f.serve(fast, "app-token", nil)
	assert.Equal(t, http.StatusTeapot, code, "the App is the agent: nothing more to hold it to; %s", body)
}

// The router and the model list are held to the agent as well.
func TestAgentGrants_RouterAndModelList(t *testing.T) {
	f, svc := agentGrantsFixture(t)
	for slug, m := range map[string]string{"fast": "f", "big": "b", "other": "o"} {
		f.p.llms[slug].DefaultModel = m
	}
	held := func(e *delegation.Entitlements) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		ctx := context.WithValue(context.WithValue(r.Context(), "app", svc.apps[9]), agentGrantsKey{}, svc.apps[20])
		if e != nil {
			ctx = context.WithValue(ctx, delegatedEntitlementsKey{}, e.Normalize())
		}
		return r.WithContext(ctx)
	}
	smart := RouterRef{Kind: RouterKindModel, ID: 7, Slug: "smart"}
	_, _, err := f.p.resolveRoute(held(nil), smart, "fast", nil)
	assert.NoError(t, err, "the agent holds fast")
	_, status, err := f.p.resolveRoute(held(nil), smart, "big", nil)
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "the router may not pick what the agent does not hold")
	assert.Equal(t, http.StatusForbidden, status)
	_, _, err = f.p.resolveRoute(held(&delegation.Entitlements{LLMs: []uint{2}}), smart, "fast", nil)
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "the agent holds fast, the user does not")

	list := func(e *delegation.Entitlements) []string {
		w := httptest.NewRecorder()
		f.p.handleUnifiedListModels(w, held(e))
		require.Equal(t, http.StatusOK, w.Code)
		return modelIDs(t, w.Body.Bytes())
	}
	assert.Equal(t, []string{"fast/f"}, list(nil), "neither the other LLMs nor the router, which App 9 holds alone")
	svc.apps[20].ModelRouters = svc.apps[9].ModelRouters
	assert.Equal(t, []string{"fast/f", "smart/big", "smart/fast"}, list(nil), "the agent holds the router as well")
	svc.apps[20].LLMs = append(svc.apps[20].LLMs, *f.p.llms["other"])
	assert.Equal(t, []string{"other/o"}, list(&delegation.Entitlements{LLMs: []uint{2, 4}}), "what the App, the agent and the user all hold")
}

// Whatever the credential: a Studio OAuth client bound to an agent, used
// with a token for another App of the user's.
func TestAgentGrants_StudioOAuthClient(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	require.NoError(t, f.proxy.loadResources())
	token := f.mintOAuthToken(t, "token-b-for-b", f.userB.ID, &f.appB.ID, oauthscope.MCP)
	agentID := f.appB.ID
	f.proxy.credValidator.SetAuthHooks(&AuthHooks{ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
		require.Equal(t, AuthMethodOAuth, id.Method)
		id.AgentID = strconv.FormatUint(uint64(agentID), 10)
		return nil
	}})
	serve := func() (code int, served bool) {
		rr := httptest.NewRecorder()
		f.proxy.credValidator.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true })).
			ServeHTTP(rr, mcpListRequest(t, f.toolB.Slug, token))
		return rr.Code, served
	}
	code, served := serve()
	assert.Equal(t, http.StatusOK, code)
	assert.True(t, served)
	agentID = f.appA.ID
	code, served = serve()
	assert.Equal(t, http.StatusUnauthorized, code, "App B holds the tool, the client's agent does not: as for an App without it")
	assert.False(t, served, "a refused request goes no further")
}

// A hand-off whose identity does not parse is none: the agent it named
// would be lost, and its grants with it.
func TestAuthHandoff_UnreadableIdentity(t *testing.T) {
	p := &Proxy{failoverToken: newFailoverToken()}
	id := &AuthIdentity{Method: AuthMethodToken}
	id.AppID, id.AgentID = 9, "20"
	h := http.Header{}
	require.True(t, authHandoffHeaders(WithAuthIdentity(t.Context(), id), h))
	h.Set(hdrFailoverToken, p.failoverToken)
	r := &http.Request{Header: h}
	got, ok := p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.Equal(t, "20", got.AgentID)
	h.Set(hdrAuthHandoffIdentity, "{")
	_, ok = p.parseAuthHandoff(r)
	assert.False(t, ok)
}
