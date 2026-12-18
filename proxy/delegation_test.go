package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// entitlementsService is a service that gives users' entitlements
// (services.UserEntitlementsSource), and nothing else.
type entitlementsService struct {
	services.ServiceInterface
	ents  map[uint]*delegation.Entitlements
	err   error
	asked int
}

func (s *entitlementsService) UserEntitlements(_ context.Context, userID uint) (*delegation.Entitlements, error) {
	s.asked++
	if s.err != nil {
		return nil, s.err
	}
	return s.ents[userID], nil
}

// delegationFixture is a gateway with LLMs fast (1), big (2, failing over
// to spare), spare (3) and other (4), datasource docs (5), and Model
// Router smart (7) reaching fast and big.
type delegationFixture struct {
	cv  *CredentialValidator
	p   *Proxy
	svc *entitlementsService
}

func newDelegationFixture(t *testing.T) *delegationFixture {
	t.Helper()
	fast := &models.LLM{ID: 1, Name: "Fast"}
	big := &models.LLM{ID: 2, Name: "Big", Failover: models.LLMFailover{Targets: []models.LLMFailoverTarget{{LLMID: 3, Model: "m"}}}}
	spare := &models.LLM{ID: 3, Name: "Spare"}
	other := &models.LLM{ID: 4, Name: "Other"}
	p := &Proxy{
		llms:          map[string]*models.LLM{"fast": fast, "big": big, "spare": spare, "other": other},
		llmsByID:      map[uint]*models.LLM{1: fast, 2: big, 3: spare, 4: other},
		datasources:   map[string]*models.Datasource{"docs": {ID: 5}},
		failoverToken: newFailoverToken(),
	}
	p.SetRouteResolver(&fakeResolver{
		ref:    RouterRef{Kind: RouterKindModel, ID: 7, Slug: "smart"},
		routes: map[string]fakeRoute{"fast": {llmID: 1}, "big": {llmID: 2}},
	})
	svc := &entitlementsService{ents: map[uint]*delegation.Entitlements{}}
	return &delegationFixture{cv: &CredentialValidator{p: p, service: svc}, p: p, svc: svc}
}

// request is a request for path by user 42 through an agent, delegated or
// not, carrying tool on its context as authorizeToolAccess would.
func delegatedRequest(path string, delegated bool, tool *models.Tool) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	id := &AuthIdentity{Method: AuthMethodToken, Delegated: delegated}
	id.AppID, id.UserID = 9, 42
	ctx := WithAuthIdentity(r.Context(), id)
	if tool != nil {
		ctx = context.WithValue(ctx, "tool", tool)
	}
	return r.WithContext(ctx)
}

// enforce runs the policy and returns the status it answered (0: passed)
// and the error code.
func (f *delegationFixture) enforce(r *http.Request) (int, string) {
	w := httptest.NewRecorder()
	if _, refused := f.cv.enforceDelegation(w, r); !refused {
		return 0, ""
	}
	var body struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body.Error
}

func (f *delegationFixture) entitle(e *delegation.Entitlements) { f.svc.ents[42] = e.Normalize() }

func markRouter(r *http.Request, p *Proxy) *http.Request {
	r.Header.Set(hdrRouterOrigin, "smart")
	r.Header.Set(hdrRouterKind, string(RouterKindModel))
	r.Header.Set(hdrFailoverToken, p.failoverToken)
	return r
}

func markFailover(r *http.Request, p *Proxy, origin string) *http.Request {
	r.Header.Set(hdrFailoverOrigin, origin)
	r.Header.Set(hdrFailoverAttempt, "1")
	r.Header.Set(hdrFailoverToken, p.failoverToken)
	return r
}

// TAS-84 znqr.25, contract section 5: a request an agent makes for a user
// reaches only what the user is entitled to, by the rules the App's grants
// follow; anything else is a 403 subject_not_entitled.
func TestEnforceDelegation_Targets(t *testing.T) {
	f := newDelegationFixture(t)
	f.entitle(&delegation.Entitlements{LLMs: []uint{1}, Datasources: []uint{5}, Tools: []uint{11}})
	search := &models.Tool{ID: 11}
	write := &models.Tool{ID: 12}

	for _, tc := range []struct {
		name string
		r    *http.Request
		want int
	}{
		{"an entitled LLM", delegatedRequest("/llm/rest/fast/v1/chat/completions", true, nil), 0},
		{"an LLM the user is not entitled to", delegatedRequest("/llm/rest/big/v1/chat/completions", true, nil), http.StatusForbidden},
		{"a route naming an entitled LLM", delegatedRequest("/ai/fast/v1/chat/completions", true, nil), 0},
		{"a route naming another LLM", delegatedRequest("/ai/other/v1/chat/completions", true, nil), http.StatusForbidden},
		{"a route naming a router (checked where it routes)", delegatedRequest("/ai/smart/v1/chat/completions", true, nil), 0},
		{"an entitled datasource", delegatedRequest("/datasource/docs", true, nil), 0},
		{"an unknown datasource", delegatedRequest("/datasource/nope", true, nil), http.StatusForbidden},
		{"an entitled tool", delegatedRequest("/tools/search/mcp", true, search), 0},
		{"a tool the user is not entitled to", delegatedRequest("/tools/write/mcp", true, write), http.StatusForbidden},
		{"a tool path with no tool resolved", delegatedRequest("/tools/write/mcp", true, nil), http.StatusForbidden},
		{"a path naming nothing", delegatedRequest("/v1/models", true, nil), 0},
		{"not delegated: the App's grants alone", delegatedRequest("/llm/rest/big/v1/chat/completions", false, nil), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, code := f.enforce(tc.r)
			assert.Equal(t, tc.want, status)
			if tc.want == http.StatusForbidden {
				assert.Equal(t, authidentity.ErrSubjectNotEntitled, code)
			}
		})
	}

	f.svc.asked = 0
	_, _ = f.enforce(delegatedRequest("/llm/rest/big/v1/chat/completions", false, nil))
	assert.Zero(t, f.svc.asked, "a request that is not delegated reads no entitlements")

	f.entitle(delegation.Unrestricted())
	status, _ := f.enforce(delegatedRequest("/llm/rest/other/v1/chat/completions", true, nil))
	assert.Zero(t, status, "no group filtering: the App's grants alone")
}

// Router and failover inheritance follow the App's rules: the user must
// hold the router the trusted marker names (and the router reach the LLM),
// or the failover origin, by those same rules.
func TestEnforceDelegation_Inheritance(t *testing.T) {
	f := newDelegationFixture(t)
	inner := func(path string) *http.Request { return delegatedRequest(path, true, nil) }

	f.entitle(&delegation.Entitlements{ModelRouters: []uint{7}})
	status, _ := f.enforce(markRouter(inner("/llm/call/big/v1/chat/completions"), f.p))
	assert.Zero(t, status, "the router the user holds reaches big")
	status, _ = f.enforce(markRouter(inner("/llm/call/other/v1/chat/completions"), f.p))
	assert.Equal(t, http.StatusForbidden, status, "the router does not reach other")
	status, _ = f.enforce(inner("/llm/call/big/v1/chat/completions"))
	assert.Equal(t, http.StatusForbidden, status, "without the marker the router grants nothing")
	forged := markRouter(inner("/llm/call/big/v1/chat/completions"), f.p)
	forged.Header.Set(hdrFailoverToken, "guess")
	status, _ = f.enforce(forged)
	assert.Equal(t, http.StatusForbidden, status, "a forged marker grants nothing")

	status, _ = f.enforce(markFailover(markRouter(inner("/llm/call/spare/v1/chat/completions"), f.p), f.p, "big"))
	assert.Zero(t, status, "spare is big's failover rung, and big was reached through the router")

	f.entitle(&delegation.Entitlements{LLMs: []uint{1}})
	status, _ = f.enforce(markRouter(inner("/llm/call/fast/v1/chat/completions"), f.p))
	assert.Zero(t, status, "an LLM the user holds directly, whichever router picked it")
	status, _ = f.enforce(markRouter(inner("/llm/call/big/v1/chat/completions"), f.p))
	assert.Equal(t, http.StatusForbidden, status, "the App's router is not the user's")
	status, _ = f.enforce(markFailover(inner("/llm/call/spare/v1/chat/completions"), f.p, "big"))
	assert.Equal(t, http.StatusForbidden, status, "the origin is not the user's")

	f.entitle(&delegation.Entitlements{LLMs: []uint{2}})
	status, _ = f.enforce(markFailover(inner("/llm/call/spare/v1/chat/completions"), f.p, "big"))
	assert.Zero(t, status, "the rung of an LLM the user holds")
}

// The policy fails closed: entitlements that cannot be read are a 503, a
// user with none known (or no user) is entitled to nothing.
func TestEnforceDelegation_FailsClosed(t *testing.T) {
	f := newDelegationFixture(t)
	r := func() *http.Request { return delegatedRequest("/llm/rest/fast/v1/chat/completions", true, nil) }

	status, _ := f.enforce(r())
	assert.Equal(t, http.StatusForbidden, status, "no entitlements known for the user")

	f.svc.err = errors.New("database down")
	status, _ = f.enforce(r())
	assert.Equal(t, http.StatusServiceUnavailable, status)
	f.svc.err = nil

	f.entitle(delegation.Unrestricted())
	noUser := r()
	AuthIdentityFromContext(noUser.Context()).UserID = 0
	status, _ = f.enforce(noUser)
	assert.Equal(t, http.StatusForbidden, status, "a delegated request with no user")

	f.cv.service = struct{ services.ServiceInterface }{}
	status, _ = f.enforce(r())
	assert.Equal(t, http.StatusServiceUnavailable, status, "a gateway that cannot read entitlements")
}

// The router picks only what the user may reach: the router itself, or,
// for a Model Router the user does not hold, the LLMs the user holds
// directly. A Semantic Router the user does not hold is refused.
func TestResolveRoute_Delegated(t *testing.T) {
	f := newDelegationFixture(t)
	app := &models.App{ModelRouters: []models.ModelRouter{{ID: 7}}}
	route := func(e *delegation.Entitlements, model string) (int, error) {
		r := httptest.NewRequest(http.MethodPost, "/ai/smart/v1/chat/completions", nil)
		ctx := context.WithValue(r.Context(), "app", app)
		if e != nil {
			ctx = context.WithValue(ctx, delegatedEntitlementsKey{}, e.Normalize())
		}
		_, status, err := f.p.resolveRoute(r.WithContext(ctx), RouterRef{Kind: RouterKindModel, ID: 7, Slug: "smart"}, model, nil)
		return status, err
	}

	status, err := route(nil, "big")
	require.NoError(t, err, "not delegated")
	assert.Equal(t, http.StatusOK, status)
	_, err = route(&delegation.Entitlements{ModelRouters: []uint{7}}, "big")
	assert.NoError(t, err, "the user holds the router")
	_, err = route(&delegation.Entitlements{LLMs: []uint{1}}, "fast")
	assert.NoError(t, err, "an LLM the user holds directly")
	status, err = route(&delegation.Entitlements{LLMs: []uint{1}}, "big")
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "the router may not pick an LLM the user does not hold")
	assert.Equal(t, http.StatusForbidden, status)

	// Deprecated: an App reaching the router through its own LLMs, for a
	// user who does not hold the router either: the pick must be an LLM
	// both hold.
	routed := app
	app = &models.App{ID: 10, LLMs: []models.LLM{*f.p.llms["fast"], *f.p.llms["big"]}}
	_, err = route(&delegation.Entitlements{LLMs: []uint{1}}, "fast")
	assert.NoError(t, err, "both hold fast")
	_, err = route(&delegation.Entitlements{LLMs: []uint{1}}, "big")
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "the App holds big, the user does not")
	app.LLMs = []models.LLM{*f.p.llms["fast"]}
	_, err = route(&delegation.Entitlements{LLMs: []uint{2}}, "big")
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "the user holds big, the App does not")
	app = routed

	f.p.SetRouteResolver(&fakeResolver{ref: RouterRef{Kind: RouterKindSemantic, ID: 8, Slug: "sem"}, routes: map[string]fakeRoute{"x": {llmID: 1}}})
	app.SemanticRouters = []models.SemanticRouter{{ID: 8}}
	r := httptest.NewRequest(http.MethodPost, "/ai/sem/v1/chat/completions", nil)
	ctx := context.WithValue(context.WithValue(r.Context(), "app", app), delegatedEntitlementsKey{}, (&delegation.Entitlements{LLMs: []uint{1}}).Normalize())
	_, status, err = f.p.resolveRoute(r.WithContext(ctx), RouterRef{Kind: RouterKindSemantic, ID: 8, Slug: "sem"}, "x", nil)
	assert.ErrorIs(t, err, ErrRouteNoCandidates, "a Semantic Router the user does not hold")
	assert.Equal(t, http.StatusForbidden, status)
}

// The loopback hands the narrowing to the inner hop; a hand-off without
// it is not narrowed, and a client cannot send it.
func TestAuthHandoffCarriesDelegation(t *testing.T) {
	p := &Proxy{failoverToken: newFailoverToken()}
	id := &AuthIdentity{Method: AuthMethodToken, Delegated: true}
	id.AppID, id.UserID = 9, 42
	h := http.Header{}
	require.True(t, authHandoffHeaders(WithAuthIdentity(context.Background(), id), h))
	assert.Equal(t, "1", h.Get(hdrAuthHandoffDelegated))

	r := httptest.NewRequest(http.MethodPost, "/llm/call/fast/v1/chat/completions", nil)
	r.Header = h
	r.Header.Set(hdrFailoverToken, p.failoverToken)
	got, ok := p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.True(t, got.Delegated)
	assert.EqualValues(t, 42, got.UserID)

	stripAuthHandoffHeaders(r.Header)
	assert.Empty(t, r.Header.Get(hdrAuthHandoffDelegated))

	id.Delegated = false
	h = http.Header{}
	require.True(t, authHandoffHeaders(WithAuthIdentity(context.Background(), id), h))
	assert.Empty(t, h.Get(hdrAuthHandoffDelegated))
}

// An ID-JAG token is the agent acting for its identity's user; a consented
// token is the user's own access through the App, not narrowed.
func TestOAuthIdentity_IDJAGIsDelegated(t *testing.T) {
	app := &models.App{ID: 9}
	consented, err := oauthIdentity(app, 42, "cli", &models.AccessToken{UserID: 42})
	require.NoError(t, err)
	assert.False(t, consented.Delegated)

	idjag, err := oauthIdentity(app, 42, "cli", &models.AccessToken{UserID: 42, Grant: models.AccessTokenGrantIDJAG,
		Identity: `{"subject":{"iss":"https://idp.example","id":"alice","verification":"verified"}}`})
	require.NoError(t, err)
	assert.True(t, idjag.Delegated)
	assert.EqualValues(t, 42, idjag.UserID)
}

// appService is entitlementsService that also reads Apps.
type appService struct {
	*entitlementsService
	apps map[uint]*models.App
}

func (s *appService) GetAppByID(id uint) (*models.App, error) {
	if a, ok := s.apps[id]; ok {
		return a, nil
	}
	return nil, errors.New("record not found")
}

// Native token auth marks the requests it narrows: a token acting as its
// user (R12), and an agent's token acting for one (ForUserID, the agent
// App kept); a bound client's own token is not narrowed.
func TestTokenAuth_MarksDelegation(t *testing.T) {
	f := newDelegationFixture(t)
	fast := f.p.llms["fast"]
	agent := &models.App{ID: 9, IsActive: true, LLMs: []models.LLM{*fast}}
	f.cv.service = &appService{entitlementsService: f.svc, apps: map[uint]*models.App{9: agent}}
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "fast")
	tokens.accept("own", 9)
	forUser := tokens.results["Bearer own"]
	forUser.ForUserID = 42
	tokens.results["Bearer for-user"] = forUser
	asUser := tokens.results["Bearer own"]
	asUser.UserID = 42
	tokens.results["Bearer as-user"] = asUser
	f.cv.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	seen := func(token string) *AuthIdentity {
		var id *AuthIdentity
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/fast/v1/chat/completions", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		require.True(t, f.cv.tokenAuth(w, r, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			id = AuthIdentityFromContext(r.Context())
		})))
		require.NotNil(t, id, "served: %d %s", w.Code, w.Body.String())
		return id
	}

	own := seen("own")
	assert.False(t, own.Delegated)
	assert.Zero(t, own.UserID)

	id := seen("for-user")
	assert.True(t, id.Delegated)
	assert.EqualValues(t, 42, id.UserID, "the user the agent acts for")
	assert.EqualValues(t, 9, id.AppID, "the agent App is kept")

	id = seen("as-user")
	assert.True(t, id.Delegated)
	assert.EqualValues(t, 42, id.UserID)

	// Through the whole middleware the policy applies: the agent holds
	// fast, the user it acts for must too.
	through := func(token string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/fast/v1/chat/completions", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	code, body := through("for-user")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Contains(t, body, authidentity.ErrSubjectNotEntitled)
	code, _ = through("own")
	assert.Equal(t, http.StatusTeapot, code, "the agent's own token is not narrowed")
	f.entitle(&delegation.Entitlements{LLMs: []uint{1}})
	code, body = through("for-user")
	assert.Equal(t, http.StatusTeapot, code, body)
}

// An identity refusal of a bound client's token (a service-only issuer in
// subject_mode auto is refused as an unlinked user) logs the client and
// the App it is bound to, so an admin can tell whose tokens are refused;
// never the token.
func TestIdentityRefusalLogsClientAndApp(t *testing.T) {
	logs := captureLogs(t)
	f := newDelegationFixture(t)
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "fast")
	tokens.results["Bearer secret-token-value"] = TokenAuthResult{Outcome: TokenAuthRefused, IssuerSlug: "idp", ClientID: "agent-cli", AppID: 20,
		Err: authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "no user is linked to the subject on this gateway")}
	f.cv.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})

	r := httptest.NewRequest(http.MethodPost, "/llm/rest/fast/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer secret-token-value")
	w := httptest.NewRecorder()
	require.True(t, f.cv.tokenAuth(w, r, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("served") })))
	assert.Equal(t, http.StatusForbidden, w.Code)

	line := logs.String()
	assert.Contains(t, line, `"message":"identity refusal"`)
	assert.Contains(t, line, `"code":"subject_not_provisioned"`)
	assert.Contains(t, line, `"client_id":"agent-cli"`)
	assert.Contains(t, line, `"app_id":20`)
	assert.Contains(t, line, `"issuer":"idp"`)
	assert.NotContains(t, line, "secret-token-value")
}
