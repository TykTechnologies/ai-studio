package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

func TestWhatIfRuns(t *testing.T) {
	f := newWorkspaceFixture(t)
	ana := &models.User{Email: "ana@example.test", Name: "Ana"}
	ben := &models.User{Email: "ben@example.test", Name: "Ben"}
	require.NoError(t, f.db.Create(ana).Error)
	require.NoError(t, f.db.Create(ben).Error)
	do := func(h gin.HandlerFunc, as *models.User, id uint, body string) *httptest.ResponseRecorder {
		c, w := f.ctx(nil, "")
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Set("user", as)
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(id)}}
		h(c)
		c.Writer.WriteHeaderNow()
		return w
	}
	run := func(w *httptest.ResponseRecorder, want int) WhatIfRun {
		t.Helper()
		require.Equal(t, want, w.Code, w.Body.String())
		var out WhatIfRunResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Data
	}
	list := func(as *models.User) (out WhatIfRunList) {
		t.Helper()
		w := do(f.api.listWhatIfRuns, as, 0, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	const levers = `"levers":[{"id":"unused_mcp_tools"},{"id":"truncate_tool_results","params":{"max_tokens":1000}}]`
	const period = `{"name":" December ","start_date":"2026-12-01","end_date":"2026-12-02","agent_type_id":"codex","project_id":0,` + levers + `}`
	if !config.IsEnterprise() {
		for _, h := range []gin.HandlerFunc{f.api.createWhatIfRun, f.api.listWhatIfRuns, f.api.getWhatIfRun, f.api.updateWhatIfRun, f.api.deleteWhatIfRun} {
			assert.Equal(t, http.StatusPaymentRequired, do(h, ana, 1, period).Code)
		}
		return
	}
	made := run(do(f.api.createWhatIfRun, ana, 0, period), http.StatusAccepted)
	assert.Equal(t, []any{"December", "Ana", true, false, models.WhatIfRunning, "codex", "2026-12-01", "2026-12-02"},
		[]any{made.Name, made.CreatedByName, made.Own, made.Shared, made.Status, made.AgentTypeID, *made.StartDate, *made.EndDate})
	assert.Nil(t, made.Baseline, "no figures before it is done")
	var stored models.WhatIfResult
	require.NoError(t, f.db.First(&stored, made.ID).Error)
	assert.True(t, stored.Scope.To.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)), "the last day counts")
	assert.Equal(t, http.StatusConflict, do(f.api.createWhatIfRun, ana, 0, period).Code)

	// Nobody else sees it until it is shared, and nobody else changes it.
	assert.Equal(t, http.StatusNotFound, do(f.api.getWhatIfRun, ben, made.ID, "").Code)
	assert.Equal(t, http.StatusNotFound, do(f.api.deleteWhatIfRun, ben, made.ID, "").Code)
	assert.Empty(t, list(ben).Data)
	assert.Equal(t, ledger.MaxRetentionDays(f.db), list(ben).RetentionDays, "SQLite allows less than the default")
	assert.True(t, run(do(f.api.updateWhatIfRun, ana, made.ID, `{"shared":true}`), http.StatusOK).Shared)
	seen := run(do(f.api.getWhatIfRun, ben, made.ID, ""), http.StatusOK)
	assert.Equal(t, []any{false, "December"}, []any{seen.Own, seen.Name})
	assert.Equal(t, http.StatusForbidden, do(f.api.updateWhatIfRun, ben, made.ID, `{"name":"x"}`).Code)
	assert.Equal(t, http.StatusForbidden, do(f.api.deleteWhatIfRun, ben, made.ID, "").Code)

	// A full administrator can delete what is shared, for when its user is gone.
	root := &models.User{Email: "root@example.test", Name: "Root", IsAdmin: true}
	require.NoError(t, f.db.Create(root).Error)
	assert.Equal(t, http.StatusForbidden, do(f.api.updateWhatIfRun, root, made.ID, `{"name":"x"}`).Code)
	left := models.WhatIfResult{Name: "left", CreatedBy: 9999, Shared: true, Status: models.WhatIfDone}
	private := models.WhatIfResult{Name: "private", CreatedBy: 9999, Status: models.WhatIfDone}
	require.NoError(t, f.db.Create(&left).Error)
	require.NoError(t, f.db.Create(&private).Error)
	assert.Equal(t, http.StatusForbidden, do(f.api.deleteWhatIfRun, ben, left.ID, "").Code)
	assert.Equal(t, http.StatusNoContent, do(f.api.deleteWhatIfRun, root, left.ID, "").Code)
	assert.Equal(t, http.StatusNotFound, do(f.api.deleteWhatIfRun, root, private.ID, "").Code)

	// Sessions go in and out by their own ids.
	unit := uint(77)
	rollup := models.LedgerSessionRollup{AppID: 1, UserID: 2, SessionID: "s", WorkUnitID: &unit, StartedAt: time.Now(), EndedAt: time.Now()}
	require.NoError(t, f.db.Create(&rollup).Error)
	sessions := run(do(f.api.createWhatIfRun, ben, 0, `{"name":"S","session_ids":[77],`+levers+`}`), http.StatusAccepted)
	assert.Equal(t, []uint{77}, sessions.SessionIDs)
	stored = models.WhatIfResult{}
	require.NoError(t, f.db.First(&stored, sessions.ID).Error)
	stored.Status = models.WhatIfDone
	stored.Currency = "USD"
	stored.Baseline = models.WhatIfTotals{Calls: 3, CoveredCalls: 2, CostNanos: 5e8, LeftOut: []models.WhatIfLeftOut{
		{SessionRollupID: rollup.ID, Calls: 1, Reason: models.WhatIfCurrency}, {SessionRollupID: 999, Reason: models.WhatIfSessionGone}}}
	stored.Levers = []models.WhatIfLever{{ID: "unused_mcp_tools", Level: "ledger", Baseline: &stored.Baseline, Projected: &models.WhatIfTotals{CostNanos: 25e7},
		Items: []models.WhatIfItem{{Name: "jira", Blocks: 1, Tokens: 9, CostNanos: 25e7}}, ItemCount: 1}, {ID: "compression", Skipped: models.WhatIfNotAvailable}}
	asked := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)
	stored.Levers = append(stored.Levers, models.WhatIfLever{ID: "tool_rule", Level: "ledger", Matches: &models.WhatIfMatches{Calls: 3, CheckedCalls: 2, ToolCalls: 5,
		Matched: 1, NotEvaluable: 1, Reasons: []models.WhatIfUnclear{{Reason: models.WhatIfInputNotCaptured, Calls: 1}}, Incomplete: []models.WhatIfReason{models.WhatIfRowLimit}, SessionCount: 2, Sessions: []models.WhatIfMatchedSession{
			{SessionRollupID: rollup.ID, Matched: 1, Calls: []models.WhatIfMatchedCall{{RecordID: 8, At: asked, Tool: "mcp__jira__delete"}}},
			{NotEvaluable: 1, Calls: []models.WhatIfMatchedCall{{RecordID: 9, At: asked, Tool: "ReadMcpResourceTool", NotEvaluable: true}}}}}})
	stored.Prices = []models.ModelPrice{{ID: 4, ModelName: "large", Vendor: "anthropic", CPT: 5e-6, CPIT: 1e-6, CacheWritePT: 1.25e-6, CacheWrite1hPT: 2e-6, CacheReadPT: 1e-7}}
	require.NoError(t, f.db.Save(&stored).Error)
	done := run(do(f.api.getWhatIfRun, ben, sessions.ID, ""), http.StatusOK)
	require.NotNil(t, done.Baseline)
	assert.Equal(t, []any{LedgerCoverage{3, 2}, 0.5}, []any{done.Baseline.LedgerCoverage, done.Baseline.Cost})
	assert.Equal(t, []WhatIfMissing{{SessionID: &unit, Calls: 1, Reason: models.WhatIfCurrency}, {Reason: models.WhatIfSessionGone}}, done.Baseline.LeftOut)
	assert.Equal(t, 0.25, done.Levers[0].Projected.Cost)
	assert.Equal(t, []WhatIfResultItem{{"jira", 1, 9, 0.25}}, done.Levers[0].Items)
	assert.Nil(t, done.Levers[1].Projected, "not a saving of 0")
	assert.Nil(t, done.Levers[1].Matches)
	assert.Equal(t, &WhatIfMatches{Calls: 3, CheckedCalls: 2, ToolCalls: 5, Matched: 1, NotEvaluable: 1, Reasons: []WhatIfUnclear{{models.WhatIfInputNotCaptured, 1}}, Incomplete: []models.WhatIfReason{models.WhatIfRowLimit}, SessionCount: 2,
		Sessions: []WhatIfMatchedSession{{SessionID: &unit, Matched: 1, Calls: []WhatIfMatchedCall{{8, asked, "mcp__jira__delete", false}}},
			{NotEvaluable: 1, Calls: []WhatIfMatchedCall{{9, asked, "ReadMcpResourceTool", true}}}}}, done.Levers[2].Matches)
	for _, r := range list(ben).Data {
		if r.ID == sessions.ID {
			require.NotNil(t, r.Levers[2].Matches)
			assert.Equal(t, []any{int64(1), []WhatIfMatchedSession{}}, []any{r.Levers[2].Matches.Matched, r.Levers[2].Matches.Sessions}, "a list has counts only")
		}
	}
	price := WhatIfPrice{ModelName: "large", Vendor: "anthropic", CPT: 5e-6, CPIT: 1e-6, CacheWritePT: 1.25e-6, CacheWrite1hPT: 2e-6, CacheReadPT: 1e-7, Currency: "USD"}
	assert.Equal(t, []any{[]WhatIfPrice{}, true}, []any{done.Prices, done.PricesWithheld}, "not without the right to read model prices, also for its user")
	// read is a run as a user with these permissions gets it.
	read := func(as *models.User, perms ...authz.Permission) WhatIfRun {
		return run(do(func(c *gin.Context) {
			authz.WithContext(c, authz.NewContext(as.ID, false, func() (authz.Set, error) { return authz.NewSet(perms...), nil }))
			f.api.getWhatIfRun(c)
		}, as, sessions.ID, ""), http.StatusOK)
	}
	analytics, prices := authz.Read("analytics"), authz.Read("model-prices")
	own := read(ben, analytics, prices)
	assert.Equal(t, []any{[]WhatIfPrice{price}, false}, []any{own.Prices, own.PricesWithheld})
	assert.Equal(t, http.StatusNotFound, do(f.api.getWhatIfRun, ana, sessions.ID, "").Code)
	run(do(f.api.updateWhatIfRun, ben, sessions.ID, `{"shared":true}`), http.StatusOK)
	seen = read(ana, analytics, prices)
	assert.Equal(t, []any{[]WhatIfPrice{price}, false}, []any{seen.Prices, seen.PricesWithheld})
	seen = read(ana, analytics)
	assert.Equal(t, []any{[]WhatIfPrice{}, true, contextledger.LevelLedger}, []any{seen.Prices, seen.PricesWithheld, seen.Levers[0].Level})
	run(do(f.api.updateWhatIfRun, ben, sessions.ID, `{"shared":false}`), http.StatusOK)
	require.NoError(t, f.db.Exec("UPDATE whatif_results SET prices = 'null' WHERE id = ?", sessions.ID).Error)
	for _, perms := range [][]authz.Permission{{analytics}, {analytics, prices}} {
		none := read(ben, perms...)
		assert.Equal(t, []any{[]WhatIfPrice{}, false}, []any{none.Prices, none.PricesWithheld}, "a run without prices")
	}
	require.NoError(t, f.db.Save(&stored).Error)

	both := list(ben)
	assert.Equal(t, int64(2), both.Meta.TotalCount)
	require.Len(t, both.Data, 2)
	assert.Equal(t, []uint{sessions.ID, made.ID}, []uint{both.Data[0].ID, both.Data[1].ID})
	assert.Empty(t, both.Data[0].Levers[0].Items)
	assert.Equal(t, []any{[]WhatIfPrice{}, false}, []any{both.Data[0].Prices, both.Data[0].PricesWithheld})
	assert.Len(t, list(ana).Data, 1)

	for name, body := range map[string]string{
		"no name": `{"session_ids":[77],` + levers + `}`, "long name": `{"name":"` + strings.Repeat("x", 201) + `","session_ids":[77],` + levers + `}`,
		"no scope": `{"name":"x",` + levers + `}`, "no levers": `{"name":"x","session_ids":[77]}`, "unknown session": `{"name":"x","session_ids":[78],` + levers + `}`,
		"not a day": `{"name":"x","start_date":"2026-12-1","end_date":"2026-12-02",` + levers + `}`, "no end": `{"name":"x","start_date":"2026-12-01",` + levers + `}`,
		"agent type": `{"name":"x","start_date":"2026-12-01","end_date":"2026-12-02","agent_type_id":"a b",` + levers + `}`, "not json": `{`,
	} {
		assert.Equal(t, http.StatusBadRequest, do(f.api.createWhatIfRun, ben, 0, body).Code, name)
	}
	assert.Equal(t, http.StatusNoContent, do(f.api.deleteWhatIfRun, ana, made.ID, "").Code)
	assert.Equal(t, http.StatusNotFound, do(f.api.getWhatIfRun, ana, made.ID, "").Code)
}

// A shared run can be of any App, so its readers are those who read the figures
// of all: rights in a Workspace or on a project do not do.
func TestWhatIfRoutes_NeedAnalyticsOfAllApps(t *testing.T) {
	f := newWorkspaceFixture(t)
	callers := f.callers(authz.Read("analytics"), authz.Read("apps"), authz.Read("projects"))
	for _, route := range []string{"GET /api/v1/analytics/what-if", "POST /api/v1/analytics/what-if", "GET /api/v1/analytics/what-if/:id",
		"PATCH /api/v1/analytics/what-if/:id", "DELETE /api/v1/analytics/what-if/:id"} {
		e, ok := f.api.routePerms[route]
		require.True(t, ok, route)
		assert.Empty(t, e.projectRole, route)
		for name, g := range callers {
			assert.Equal(t, name == "global", routeGatePasses(g, e.permissions(nil), e.inWorkspace), "%s: %s", route, name)
		}
	}
}

// What is in the answer depends on the caller, so no cache keeps it.
func TestWhatIfRoutes_NoStore(t *testing.T) {
	a, _ := setupTestAPI(t)
	for _, route := range []string{"GET /analytics/what-if", "POST /analytics/what-if", "GET /analytics/what-if/1", "PATCH /analytics/what-if/1"} {
		method, path, _ := strings.Cut(route, " ")
		assert.Equal(t, "no-store", performRequest(a.router, method, "/api/v1"+path, nil).Header().Get("Cache-Control"), route)
	}
}

// inputs is agent tracing with captured content.
type inputs struct {
	agenttracing.Service
	err    error
	viewer *agenttracing.Viewer
}

func (i *inputs) ToolInputs(_ context.Context, v agenttracing.Viewer, _ uint, _ [][]byte, _ string, _ agenttracing.AccessMeta, _ func([]byte, agenttracing.ToolInput)) error {
	i.viewer = &v
	return i.err
}

// A rule about commands or files is only for those who may read captured content,
// and so are its results.
func TestWhatIfRuns_ToolInputs(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("Enterprise")
	}
	f := newWorkspaceFixture(t)
	ana := &models.User{Email: "ana@example.test", Name: "Ana"}
	require.NoError(t, f.db.Create(ana).Error)
	do := func(h gin.HandlerFunc, id uint, body string, perms ...authz.Permission) *httptest.ResponseRecorder {
		c, w := f.ctx(nil, "")
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Set("user", ana)
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(id)}}
		authz.WithContext(c, authz.NewContext(ana.ID, false, func() (authz.Set, error) { return authz.NewSet(perms...), nil }))
		h(c)
		c.Writer.WriteHeaderNow()
		return w
	}
	ask := func(rule string, perms ...authz.Permission) *httptest.ResponseRecorder {
		w := do(f.api.createWhatIfRun, 0, `{"name":"x","start_date":"2026-12-01","end_date":"2026-12-02","levers":[{"id":"tool_rule","params":{"rule":"`+rule+`","outcome":"deny"}}]}`, perms...)
		require.NoError(t, f.db.Model(&models.WhatIfResult{}).Where("1 = 1").Update("status", models.WhatIfDone).Error)
		return w
	}
	analytics, content := authz.Read("analytics"), authz.Read("trace-content")
	assert.Equal(t, http.StatusAccepted, ask("mcp:jira/*", analytics).Code)
	assert.Equal(t, http.StatusForbidden, ask("shell:git *", analytics).Code)
	assert.Equal(t, http.StatusServiceUnavailable, ask("shell:git *", analytics, content).Code, "tracing is off")
	tracing := &inputs{Service: agenttracing.Unavailable()}
	f.api.service.AgentTracing = tracing
	assert.Equal(t, http.StatusForbidden, ask("read:/etc/**", analytics).Code)
	assert.Nil(t, tracing.viewer)
	tracing.err = agenttracing.ErrAuditUnavailable
	assert.Equal(t, http.StatusServiceUnavailable, ask("shell:git *", analytics, content).Code)
	tracing.err = nil
	assert.Equal(t, http.StatusAccepted, ask("shell:git *", analytics, content).Code)
	assert.Equal(t, []any{ana.ID, true}, []any{tracing.viewer.UserID, tracing.viewer.CanReadContent})

	found := &models.WhatIfMatches{Calls: 1, CheckedCalls: 1, ToolCalls: 1, Matched: 1}
	done := models.WhatIfResult{Name: "x", CreatedBy: ana.ID, Status: models.WhatIfDone, Levers: []models.WhatIfLever{
		{ID: "tool_rule", Level: contextledger.LevelPayload, Matches: found}, {ID: "tool_rule", Level: contextledger.LevelLedger, Matches: found}}}
	require.NoError(t, f.db.Create(&done).Error)
	for _, may := range []bool{true, false} {
		perms := []authz.Permission{analytics}
		if may {
			perms = append(perms, content)
		}
		var one WhatIfRunResponse
		require.NoError(t, json.Unmarshal(do(f.api.getWhatIfRun, done.ID, "", perms...).Body.Bytes(), &one))
		var all WhatIfRunList
		require.NoError(t, json.Unmarshal(do(f.api.listWhatIfRuns, 0, "", perms...).Body.Bytes(), &all))
		require.Equal(t, done.ID, all.Data[0].ID)
		for _, levers := range [][]WhatIfLeverResult{one.Data.Levers, all.Data[0].Levers} {
			require.Len(t, levers, 2)
			assert.Equal(t, []bool{may, !may, true, false}, []bool{levers[0].Matches != nil, levers[0].MatchesWithheld, levers[1].Matches != nil, levers[1].MatchesWithheld})
		}
	}
}
