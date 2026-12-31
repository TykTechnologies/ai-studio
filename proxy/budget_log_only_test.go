package proxy

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// logOnlyBudgetStub has budgets in log-only mode that are used up, beside
// what refuses.
type logOnlyBudgetStub struct {
	identityBudgetStub
	lmu               sync.Mutex
	logOnly, identity []*budget.Refusal
	refusal           error
}

func (s *logOnlyBudgetStub) CheckBudgetLogOnly(*models.App, *models.LLM) ([]*budget.Refusal, error) {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	return s.logOnly, s.refusal
}

func (s *logOnlyBudgetStub) CheckIdentityBudgetLogOnly(userID uint, agentType string) ([]*budget.Refusal, error) {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	return s.identity, s.CheckIdentityBudget(userID, agentType)
}

func (s *logOnlyBudgetStub) set(change func()) {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	change()
}

// budgetHits returns the hits of each event, per budget and in order.
func (h *failoverHarness) budgetHits() map[string][]int64 {
	h.t.Helper()
	h.complianceEvents()
	var rows []models.ComplianceEvent
	require.NoError(h.t, h.db.Where("event_type = ?", budget.LogOnlyEvent).Order("id").Find(&rows).Error)
	out := map[string][]int64{}
	for _, row := range rows {
		var hits budget.LogOnlyHits
		require.NoError(h.t, json.Unmarshal([]byte(row.Metadata), &hits))
		assert.Equal(h.t, budget.LogOnlyEventScope, row.FilterScope)
		name := string(hits.Scope) + "/" + uintString(hits.ScopeID)
		out[name] = append(out[name], hits.Hits)
	}
	return out
}

func logOnlyRefusal(scope models.BudgetScope, id uint) *budget.Refusal {
	return &budget.Refusal{Budget: string(scope) + " monthly budget", Scope: scope, ScopeID: id, Mode: models.BudgetModeLogOnly, ResetsAt: time.Now().Add(time.Hour), Err: errText("budget exceeded")}
}

// What a log-only budget would have refused goes on and is recorded: the
// first request at once, the later ones together.
func TestLogOnlyBudgets_TheRequestGoesOnAndIsRecorded(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	stub := &logOnlyBudgetStub{logOnly: []*budget.Refusal{logOnlyRefusal(models.BudgetScopeApp, 7), logOnlyRefusal(models.BudgetScopeLLM, 3)}}
	h.proxy.budgetService = stub
	paths := map[string]string{
		"/ai/primary/v1/chat/completions":         failoverChatBody,
		"/llm/rest/primary/v1/chat/completions":   failoverChatBody,
		"/llm/stream/primary/v1/chat/completions": failoverStreamBody,
	}
	for path, body := range paths {
		resp, answer := h.post(path, body)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, answer)
	}
	assert.Equal(t, map[string][]int64{"app/7": {1}, "llm/3": {1}}, h.budgetHits())
	h.proxy.logOnlyBudgets.flush()
	assert.Equal(t, map[string][]int64{"app/7": {1, 2}, "llm/3": {1, 2}}, h.budgetHits())

	var ev models.ComplianceEvent
	require.NoError(t, h.db.Where("event_type = ?", budget.LogOnlyEvent).First(&ev).Error)
	assert.Equal(t, h.app.ID, ev.AppID)
	assert.Equal(t, h.primary.ID, ev.LLMID)
	assert.Zero(t, ev.UserID)
	assert.Equal(t, "app monthly budget", ev.FilterName)
	require.NotNil(t, ev.Action)
	assert.Equal(t, "log", *ev.Action)
	require.NotNil(t, ev.RequestID)
	assert.NotEmpty(t, *ev.RequestID)
	var meta map[string]any
	require.NoError(t, json.Unmarshal([]byte(ev.Metadata), &meta))
	assert.Equal(t, true, meta["log_only"])
	assert.Equal(t, "block", meta["would_be_action"])
}

// A budget that refuses does so whatever log-only budgets there are, and
// then these record nothing: the request did not go on.
func TestLogOnlyBudgets_AnotherBudgetRefuses(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	stub := &logOnlyBudgetStub{
		logOnly: []*budget.Refusal{logOnlyRefusal(models.BudgetScopeApp, 7)},
		refusal: errText("budget exceeded: LLM monthly budget exceeded"),
	}
	h.proxy.budgetService = stub
	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, string(body), "LLM monthly budget exceeded")

	stub.set(func() { stub.refusal, stub.types = nil, map[string]bool{models.AgentTypeClaudeCode: true} })
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	token, _ := h.issueSignInToken()
	resp, body = h.post("/ai/primary/v1/chat/completions", failoverChatBody, signInBearer(token)...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, string(body), "agent type monthly budget exceeded")
	assert.Empty(t, h.budgetHits())

	stub.set(func() {
		stub.types, stub.identity = nil, []*budget.Refusal{logOnlyRefusal(models.BudgetScopeIdentity, 9)}
	})
	resp, body = h.post("/ai/primary/v1/chat/completions", failoverChatBody, signInBearer(token)...)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Equal(t, map[string][]int64{"app/7": {1}, "identity/9": {1}}, h.budgetHits())
}

// A request that fails over is one hit.
func TestLogOnlyBudgets_FailoverIsOneHit(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusServiceUnavailable), serveOpenAIText("fallback"), nil)
	h.proxy.budgetService = &logOnlyBudgetStub{logOnly: []*budget.Refusal{logOnlyRefusal(models.BudgetScopeApp, 7)}}
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	require.Len(t, h.fallbackVendor.calls(), 1)
	h.proxy.logOnlyBudgets.flush()
	assert.Equal(t, map[string][]int64{"app/7": {1}}, h.budgetHits())
}

// The later hits are recorded each interval, and a budget without any is
// forgotten.
func TestLogOnlyBudgets_Interval(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	h.proxy.logOnlyBudgets.interval = 300 * time.Millisecond
	h.proxy.budgetService = &logOnlyBudgetStub{logOnly: []*budget.Refusal{logOnlyRefusal(models.BudgetScopeApp, 7)}}
	for range 3 {
		h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	}
	require.Eventually(t, func() bool {
		h.proxy.logOnlyBudgets.mu.Lock()
		defer h.proxy.logOnlyBudgets.mu.Unlock()
		return len(h.proxy.logOnlyBudgets.budgets) == 0
	}, 10*time.Second, 20*time.Millisecond)
	var sum int64
	hits := h.budgetHits()["app/7"]
	for _, n := range hits {
		sum += n
	}
	assert.EqualValues(t, 3, sum, "%v", hits)
}
