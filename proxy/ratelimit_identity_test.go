package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// Only a verified user and a verified agent type reach the limiter: an
// asserted (R9) or declared subject counts towards no user, a declared or
// detected agent type towards no agent type (znqr.29).
func TestRateLimitRequest_OnlyVerifiedIdentityCounts(t *testing.T) {
	principal := func(v authidentity.Verification) *authidentity.Principal {
		return &authidentity.Principal{ID: "alice", Verification: v}
	}
	agentType := func(s authidentity.AgentTypeSource) *authidentity.AgentType {
		return &authidentity.AgentType{ID: "codex", Source: s}
	}
	for name, tc := range map[string]struct {
		id       authidentity.IdentityContext
		wantUser uint
		wantType string
	}{
		"App key":            {authidentity.IdentityContext{CredentialType: authidentity.CredentialAppSecret}, 0, ""},
		"verified, resolved": {authidentity.IdentityContext{Subject: principal(authidentity.VerificationVerified), UserID: 5}, 5, ""},
		"verified, unknown":  {authidentity.IdentityContext{Subject: principal(authidentity.VerificationVerified)}, 0, ""},
		"asserted":           {authidentity.IdentityContext{Subject: principal(authidentity.VerificationAsserted), UserID: 5}, 0, ""},
		"declared":           {authidentity.IdentityContext{Subject: principal(authidentity.VerificationDeclared), UserID: 5}, 0, ""},
		"registry type":      {authidentity.IdentityContext{AgentType: agentType(authidentity.AgentTypeRegistry)}, 0, "codex"},
		"token type":         {authidentity.IdentityContext{AgentType: agentType(authidentity.AgentTypeToken)}, 0, "codex"},
		"declared type":      {authidentity.IdentityContext{AgentType: agentType(authidentity.AgentTypeDeclared)}, 0, ""},
		"detected type":      {authidentity.IdentityContext{AgentType: agentType(authidentity.AgentTypeDetected)}, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/x/v1/chat/completions", nil)
			r = r.WithContext(WithAuthIdentity(r.Context(), &AuthIdentity{IdentityContext: tc.id}))
			got := rateLimitRequest(r, &models.App{ID: 1, UserID: 77})
			assert.Equal(t, tc.wantUser, got.IdentityUserID)
			assert.Equal(t, tc.wantType, got.AgentType)
			assert.Equal(t, uint(77), got.UserID, "user_id stays the App owner")
		})
	}
}

// Each identity dimension limits the traffic that carries it and nothing
// else: sign-in tokens by both, an App key by neither, whatever agent type
// the client declares.
func TestRateLimit_IdentityDimensions(t *testing.T) {
	t.Parallel()
	const path = "/llm/rest/primary/v1/chat/completions"
	for _, dim := range []string{ratelimit.DimIdentityUserID, ratelimit.DimAgentType} {
		// As a counter, and as a match condition on one shared counter.
		for _, asMatch := range []bool{false, true} {
			name := dim
			if asMatch {
				name += " match"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
				h.proxy.credValidator.signInTokensOnLLMRoutes = true
				token, at := h.issueSignInToken()
				rule := rlRule("identity", ratelimit.LimitRequests, 1)
				rule.Dimensions = []string{dim}
				if asMatch {
					value := models.AgentTypeClaudeCode
					if dim == ratelimit.DimIdentityUserID {
						value = uintString(at.UserID)
					}
					rule.Dimensions, rule.Match = nil, map[string]string{dim: value}
				}
				rl := newTestLimiter(t, true, nil)
				rl.set(h.primary.ID, rule)
				h.proxy.SetRateLimiter(rl)

				resp, body := h.post(path, failoverChatBody, signInBearer(token)...)
				require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
				assertLimitHeaders(t, resp.Header, "1", "0")
				// Another token of the same user and agent type shares the count.
				token2, _ := h.issueSignInToken()
				resp, body = h.post(path, failoverChatBody, signInBearer(token2)...)
				require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "%s", body)

				for i := 0; i < 3; i++ {
					resp, body = h.post(path, failoverChatBody, authidentity.HeaderAgentType, models.AgentTypeClaudeCode)
					require.Equal(t, http.StatusOK, resp.StatusCode, "an App key is not limited: %s", body)
				}
			})
		}
	}
}

// Two users' native tokens count apart; an /ai/ request, which crosses the
// loopback, counts once, with the identity of the outer hop.
func TestRateLimit_IdentityUserFromTokensOverTheLoopback(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	tokens := newFakeTokenAuth().enable("llm", "primary")
	for name, uid := range map[string]uint{"alice": 501, "bob": 502, "nobody": 0} {
		tokens.accept(name, h.app.ID)
		res := tokens.results["Bearer "+name]
		res.Identity = &authidentity.IdentityContext{UserID: uid,
			Subject: &authidentity.Principal{ID: name, Verification: authidentity.VerificationVerified}}
		tokens.results["Bearer "+name] = res
	}
	h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	rl := newTestLimiter(t, true, nil)
	rule := rlRule("per user", ratelimit.LimitRequests, 2)
	rule.Dimensions = []string{ratelimit.DimIdentityUserID}
	rl.set(h.primary.ID, rule)
	h.proxy.SetRateLimiter(rl)

	const path = "/ai/primary/v1/chat/completions"
	for _, want := range []int{200, 200, 429} {
		resp, body := h.post(path, failoverChatBody, signInBearer("alice")...)
		require.Equal(t, want, resp.StatusCode, "%s", body)
	}
	resp, body := h.post(path, failoverChatBody, signInBearer("bob")...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "bob has his own count: %s", body)
	for i := 0; i < 3; i++ {
		resp, body = h.post(path, failoverChatBody, signInBearer("nobody")...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "a token of no Studio user is not limited: %s", body)
	}
	assert.Len(t, rl.calls(), 7, "one check per request")
}

// An attempt that fails over is checked once per LLM: a rule on both LLMs
// that shares a counter counts the user's request once for each attempt, as
// every other dimension does, and the /ai/ hop adds none.
func TestRateLimit_IdentityFailoverOncePerAttempt(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusServiceUnavailable), serveOpenAIText("fallback"), nil)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, at := h.issueSignInToken()
	rl := newTestLimiter(t, true, nil)
	h.proxy.SetRateLimiter(rl)
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody, signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	calls := rl.calls()
	require.Len(t, calls, 2)
	for i, llm := range []string{"Primary", "Fallback"} {
		assert.Equal(t, llm, calls[i].llm)
		assert.Equal(t, at.UserID, calls[i].req.IdentityUserID)
		assert.Equal(t, models.AgentTypeClaudeCode, calls[i].req.AgentType)
	}
}

// An agent App's own key and its JWTs count together, under app_id (the
// agent's own limit) and under agent_type (from the registry, whatever type
// the client declares).
func TestRateLimit_AgentAppByKeyAndToken(t *testing.T) {
	t.Parallel()
	for _, dim := range []string{ratelimit.DimAppID, ratelimit.DimAgentType} {
		t.Run(dim, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
			tokens := newFakeTokenAuth().enable("llm", "primary")
			tokens.appKeys = true
			tokens.accept("agent-jwt", h.app.ID)
			reg := agentregistry.New([]*pb.AgentAppConfig{{AppId: uint32(h.app.ID), Name: "bot", Status: models.AgentStatusActive, AgentType: "support"}})
			h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook, ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
				agent, err := reg.Resolve(agentregistry.Request{Identity: &id.IdentityContext})
				if err != nil {
					return err
				}
				agentregistry.Apply(id, agent, r.Header)
				return nil
			}})
			rl := newTestLimiter(t, true, nil)
			rule := rlRule("agent", ratelimit.LimitRequests, 2)
			rule.Dimensions = []string{dim}
			rl.set(h.primary.ID, rule)
			h.proxy.SetRateLimiter(rl)

			const path = "/llm/rest/primary/v1/chat/completions"
			for i, tc := range []struct {
				bearer string
				want   int
			}{{h.apiKey, 200}, {"agent-jwt", 200}, {h.apiKey, 429}, {"agent-jwt", 429}} {
				resp, body := h.post(path, failoverChatBody, "Authorization", "Bearer "+tc.bearer, authidentity.HeaderAgentType, "codex")
				require.Equal(t, tc.want, resp.StatusCode, "request %d: %s", i+1, body)
			}
			assert.Equal(t, "support", rl.calls()[0].req.AgentType, "the registry's type, not the declared one")
		})
	}
}

// A personal key is its user's: its requests count towards the signed-in
// user in whichever project's member App they continue as. An App key of the
// same owner does not.
func TestRateLimit_IdentityUserFromAPersonalKey(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	svc := h.proxy.gatewayService.(*services.Service)
	s := newProjectSetup(t, h.db, svc, h.app.UserID)
	appA := cloneApp(t, h.db, svc, h.app, "Member A")
	s.member(appA, "APL-A")
	s.member(h.app, "APL-B")
	rl := newTestLimiter(t, true, nil)
	rule := rlRule("per user", ratelimit.LimitRequests, 1)
	rule.Dimensions = []string{ratelimit.DimIdentityUserID}
	rl.set(h.primary.ID, rule)
	h.proxy.SetRateLimiter(rl)

	const path = "/llm/rest/primary/v1/chat/completions"
	for i := 0; i < 2; i++ {
		resp, body := h.post(path, failoverChatBody)
		require.Equal(t, http.StatusOK, resp.StatusCode, "an App key is not limited: %s", body)
	}
	h.apiKey = s.key
	resp, body := h.post(path, failoverChatBody, projects.HeaderProject, "APL-A")
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	resp, body = h.post(path, failoverChatBody, projects.HeaderProject, "APL-B")
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "%s", body)
	assert.Equal(t, h.app.UserID, rl.calls()[2].req.IdentityUserID)
}
