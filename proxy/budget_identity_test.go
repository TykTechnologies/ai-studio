package proxy

import (
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// identityBudgetStub is a budget service that refuses the users and agent
// types in it, and notes who each check was for.
type identityBudgetStub struct {
	stubBudget
	mu     sync.Mutex
	users  map[uint]bool
	types  map[string]bool
	checks []string
}

func (s *identityBudgetStub) CheckIdentityBudget(userID uint, agentType string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks = append(s.checks, uintString(userID)+"/"+agentType)
	if s.users[userID] {
		return errText("budget exceeded: user monthly budget exceeded")
	}
	if s.types[agentType] {
		return errText("budget exceeded: agent type monthly budget exceeded")
	}
	return nil
}

type errText string

func (e errText) Error() string { return string(e) }

// identityTokens accepts name for each user, as a verified subject (a
// different App each time, when given) and, with a type, a verified type.
func identityTokens(tokens *fakeTokenAuth, name string, appID, userID uint, v authidentity.Verification, agentType *authidentity.AgentType) {
	tokens.accept(name, appID)
	res := tokens.results["Bearer "+name]
	res.Identity = &authidentity.IdentityContext{UserID: userID, Subject: &authidentity.Principal{ID: name, Verification: v}, AgentType: agentType}
	tokens.results["Bearer "+name] = res
}

// A spent user or agent type budget refuses that user or type on every
// chat route, whatever the App, and no one else (znqr.28); native calls:
// TestIdentityBudget_RefusesNativeCreates.
func TestIdentityBudget_RefusesOnEveryRoute(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	appB := cloneApp(t, h.db, h.proxy.gatewayService.(*services.Service), h.app, "App B")
	tokens := newFakeTokenAuth().enable("llm", "primary")
	tokens.appKeys = true
	verified := authidentity.VerificationVerified
	codex := func(s authidentity.AgentTypeSource) *authidentity.AgentType {
		return &authidentity.AgentType{ID: "codex", Source: s}
	}
	identityTokens(tokens, "alice-a", h.app.ID, 501, verified, nil)
	identityTokens(tokens, "alice-b", appB.ID, 501, verified, nil)
	identityTokens(tokens, "alice-asserted", h.app.ID, 501, authidentity.VerificationAsserted, nil)
	identityTokens(tokens, "bob", h.app.ID, 502, verified, nil)
	identityTokens(tokens, "bob-codex", h.app.ID, 502, verified, codex(authidentity.AgentTypeToken))
	identityTokens(tokens, "bob-declared", h.app.ID, 502, verified, codex(authidentity.AgentTypeDeclared))
	h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
	h.proxy.budgetService = &identityBudgetStub{users: map[uint]bool{501: true}, types: map[string]bool{"codex": true}}

	for _, path := range []string{"/ai/primary/v1/chat/completions", "/llm/rest/primary/v1/chat/completions", "/llm/stream/primary/v1/chat/completions"} {
		for bearer, reason := range map[string]string{
			"alice-a": "user monthly budget exceeded", "alice-b": "user monthly budget exceeded",
			"bob-codex":      "agent type monthly budget exceeded",
			"alice-asserted": "", "bob": "", "bob-declared": "", h.apiKey: "",
		} {
			body := failoverChatBody
			if path == "/llm/stream/primary/v1/chat/completions" {
				body = failoverStreamBody
			}
			resp, answer := h.post(path, body, signInBearer(bearer)...)
			if reason == "" {
				assert.Equal(t, http.StatusOK, resp.StatusCode, "%s %s: %s", path, bearer, answer)
				continue
			}
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s %s: %s", path, bearer, answer)
			assert.Contains(t, string(answer), reason, "%s %s", path, bearer)
		}
	}
}

// A call that fails over is charged once, to the user and type of the
// client's request: the failed attempt has no cost, and the /ai/ hop adds no
// record of its own.
func TestIdentityBudget_FailoverChargedOnce(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusServiceUnavailable), serveOpenAIText("fallback"), nil)
	h.addPrice("gpt-4o", models.OPENAI, 0.01)
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, at := h.issueSignInToken()
	budgets := &identityBudgetStub{}
	h.proxy.budgetService = budgets
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody, signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	waitForAnalytics(t, h.db, 2) // the attempts; the outer call's log follows
	h.proxy.waitForAnalyzers()
	records := h.chatRecords()
	charged := 0
	for _, r := range records {
		if r.Cost <= 0 {
			continue
		}
		charged++
		userID, agentType := r.AnalyticsIdentity.BudgetIdentity()
		assert.Equal(t, at.UserID, userID)
		assert.Equal(t, models.AgentTypeClaudeCode, agentType)
	}
	assert.Equal(t, 1, charged, "%+v", records)
	for _, c := range budgets.checks {
		assert.Equal(t, uintString(at.UserID)+"/"+models.AgentTypeClaudeCode, c)
	}
}
