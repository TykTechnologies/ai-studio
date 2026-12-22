package proxy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// asyncIdentityTokens accepts "alice" (user 501, verified, codex from the
// token), "bob" (user 502, the same App) and "mallory" (user 503, asserted,
// codex declared) for app on the LLM slug.
func asyncIdentityTokens(app *models.App, slug string) *fakeTokenAuth {
	tokens := newFakeTokenAuth().enable("llm", slug)
	tokens.appKeys = true
	codex := func(s authidentity.AgentTypeSource) *authidentity.AgentType {
		return &authidentity.AgentType{ID: "codex", Source: s}
	}
	identityTokens(tokens, "alice", app.ID, 501, authidentity.VerificationVerified, codex(authidentity.AgentTypeToken))
	identityTokens(tokens, "bob", app.ID, 502, authidentity.VerificationVerified, nil)
	identityTokens(tokens, "mallory", app.ID, 503, authidentity.VerificationAsserted, codex(authidentity.AgentTypeDeclared))
	return tokens
}

// assertAsyncIdentity checks the one settled record of app, and its proxy
// log, have the identity of the creating request.
func assertAsyncIdentity(t *testing.T, h *nativeHarness, app *models.App, userID uint, v authidentity.Verification, budgetUser uint, budgetType string) {
	t.Helper()
	recs := h.chatRecords(app)
	require.Len(t, recs, 1)
	rec := recs[0]
	require.Positive(t, rec.PromptTokens)
	require.NotNil(t, rec.IdentityUserID)
	assert.Equal(t, userID, *rec.IdentityUserID)
	assert.Equal(t, string(v), rec.SubjectVerification)
	assert.Equal(t, "codex", rec.AgentTypeID)
	u, at := rec.AnalyticsIdentity.BudgetIdentity()
	assert.Equal(t, budgetUser, u)
	assert.Equal(t, budgetType, at)

	var l models.ProxyLog
	require.NoError(t, h.db.Where("request_id = ? AND app_id = ?", rec.RequestID, app.ID).First(&l).Error)
	assert.Equal(t, rec.AnalyticsIdentity, l.AnalyticsIdentity, "the proxy log too")
}

// Usage that settles after its request counts towards the budgets of the
// verified user and agent type that created the resource, not of whoever
// reads the results (.370).
func TestNativeAsync_CountsForTheCreatingIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		creator    string
		userID     uint
		v          authidentity.Verification
		budgetUser uint
		budgetType string
	}{
		{"alice", 501, authidentity.VerificationVerified, 501, "codex"},
		{"mallory", 503, authidentity.VerificationAsserted, 0, ""},
	} {
		t.Run("batch downloaded by another user/"+tc.creator, func(t *testing.T) {
			t.Parallel()
			h := newNativeHarness(t, nativeHarnessOpts{})
			h.addPrice("claude-luna", 0.00001, 0.000002)
			h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: asyncIdentityTokens(h.appA, "claude").hook})
			resp, out := h.do(tc.creator, http.MethodPost, batchesPath, batchCreateBody("claude-luna"), "anthropic-version", "2023-06-01")
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			h.vendor.addBatch("msgbatch_N1", "ended")
			h.vendor.setResults("msgbatch_N1", succeededLine("a", "claude-luna", 1000, 200))
			resp, out = h.do("bob", http.MethodGet, resultsPath(h.wrap(h.llm, h.appA, "msgbatch_N1")), "")
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			assertAsyncIdentity(t, h, h.appA, tc.userID, tc.v, tc.budgetUser, tc.budgetType)
		})
		t.Run("background response settled by the reconciler/"+tc.creator, func(t *testing.T) {
			t.Parallel()
			h := newResponsesHarness(t)
			h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: asyncIdentityTokens(h.appC, "primary").hook})
			resp, out := h.do(tc.creator, http.MethodPost, "/llm/rest/primary/v1/responses", `{"model":"gpt-4o","input":"hi","background":true}`)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			h.api.complete("resp_1")
			h.proxy.reconcileNative(context.Background(), h.service.NativeResourceStore(), time.Now().Add(time.Hour))
			assertAsyncIdentity(t, h.nativeHarness, h.appC, tc.userID, tc.v, tc.budgetUser, tc.budgetType)
		})
	}
}

// A row written before the identity was kept counts for nobody.
func TestNativeAsync_RowWithoutIdentity(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t, nativeHarnessOpts{})
	h.addPrice("claude-luna", 0.00001, 0.000002)
	h.vendor.addBatch("msgbatch_OLD", "ended")
	h.vendor.setResults("msgbatch_OLD", succeededLine("a", "claude-luna", 1000, 200))
	h.seedBatchRow(h.llm, h.appA, "msgbatch_OLD")
	h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: asyncIdentityTokens(h.appA, "claude").hook})
	resp, out := h.do("alice", http.MethodGet, resultsPath(h.wrap(h.llm, h.appA, "msgbatch_OLD")), "")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	recs := h.chatRecords(h.appA)
	require.Len(t, recs, 1)
	assert.False(t, recs[0].AnalyticsIdentity.Recorded())
	assert.Equal(t, "user:alice", recs[0].OnBehalfOf)
}

// A spent user or agent type budget refuses a native create before the
// vendor sees it: a batch and a background response.
func TestIdentityBudget_RefusesNativeCreates(t *testing.T) {
	t.Parallel()
	const response = `{"model":"gpt-4o","input":"hi","background":true}`
	for name, tc := range map[string]struct {
		budgets identityBudgetStub
		reason  string
	}{
		"user":       {identityBudgetStub{users: map[uint]bool{501: true}}, "user monthly budget exceeded"},
		"agent type": {identityBudgetStub{types: map[string]bool{"codex": true}}, "agent type monthly budget exceeded"},
	} {
		budgets := &identityBudgetStub{users: tc.budgets.users, types: tc.budgets.types}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newResponsesHarness(t)
			for _, c := range []struct {
				app        *models.App
				slug, path string
				body       string
				reached    func() int
			}{
				{h.appA, "claude", batchesPath, batchCreateBody("claude-luna"), func() int { return len(h.vendor.recorded()) }},
				{h.appC, "primary", "/llm/rest/primary/v1/responses", response, func() int { return len(h.api.recorded()) }},
			} {
				h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: asyncIdentityTokens(c.app, c.slug).hook})
				h.proxy.budgetService = budgets
				resp, out := h.do("alice", http.MethodPost, c.path, c.body, "anthropic-version", "2023-06-01")
				assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", c.path, out)
				assert.Contains(t, string(out), tc.reason, c.path)
				assert.Zero(t, c.reached(), "%s: the vendor is not called", c.path)
				resp, out = h.do("bob", http.MethodPost, c.path, c.body, "anthropic-version", "2023-06-01")
				assert.Equal(t, http.StatusOK, resp.StatusCode, "%s, another user: %s", c.path, out)
			}
		})
	}
}
