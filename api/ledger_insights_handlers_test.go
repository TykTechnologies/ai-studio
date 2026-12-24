package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

func TestLedgerInsights(t *testing.T) {
	f := newWorkspaceFixture(t)
	grants := authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))
	get := func(want int, h gin.HandlerFunc, id, query string, out any) {
		t.Helper()
		c, w := f.ctx(&grants, query)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h(c)
		require.Equal(t, want, w.Code, w.Body.String())
		if want == http.StatusOK {
			assert.NotContains(t, w.Body.String(), "client-session", "the client's session id needs another permission")
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
	}
	const dates = "start_date=2026-12-01&end_date=2026-12-02"
	if !config.IsEnterprise() {
		get(http.StatusPaymentRequired, f.api.listInsights, "", dates, nil)
		get(http.StatusPaymentRequired, f.api.listCodingSessionInsights, "1", "", nil)
		return
	}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	unit := models.WorkUnit{Type: models.WorkUnitSession, AppID: 1, UserID: 2, ExternalKey: "client-session", StartedAt: at}
	require.NoError(t, f.db.Create(&unit).Error)
	var one CodingSessionInsightList
	get(http.StatusOK, f.api.listCodingSessionInsights, uintStr(unit.ID), "", &one)
	assert.Equal(t, CodingSessionInsightList{Data: []LedgerInsight{}}, one, "not looked at yet")

	s := models.LedgerSessionRollup{AppID: 1, UserID: 2, SessionID: "client-session", WorkUnitID: &unit.ID, AgentType: "codex", StartedAt: at, EndedAt: at, UpdatedAt: at,
		LedgerTotals: models.LedgerTotals{Calls: 5, CoveredCalls: 4, Usage: []models.LedgerUsage{}}}
	require.NoError(t, f.db.Create(&s).Error)
	require.NoError(t, f.db.Create(&models.LedgerDailyRollup{Day: at.Truncate(24 * time.Hour), AppID: 1, UserID: 2, AgentType: "codex", Currency: "USD", Calls: 9, CoveredCalls: 8}).Error)
	app := uint(1)
	row := models.LedgerInsight{Rule: ledger.RuleLoop, RuleVersion: 1, ScopeType: models.LedgerInsightSession, ScopeID: uintStr(s.ID), DedupeKey: "k", AppID: &app, AgentType: "codex",
		EvidenceCallIDs: []string{"11", "12"}, Details: map[string]any{"calls": 30, "tool": "Bash", "turn_id": "p1", "sub_agent": false},
		WastedTokens: 7, WastedCostNanos: 5e8, Currency: "USD", FirstCallAt: at, LastCallAt: at}
	require.NoError(t, f.db.Create(&row).Error)
	mixed := row
	mixed.ID, mixed.DedupeKey, mixed.WastedTokens, mixed.WastedCostNanos, mixed.Currency = 0, "l", 3, 0, ""
	require.NoError(t, f.db.Create(&mixed).Error)

	get(http.StatusOK, f.api.listCodingSessionInsights, uintStr(unit.ID), "", &one)
	require.Len(t, one.Data, 2)
	cost := 0.5
	want := LedgerInsight{ID: row.ID, Rule: "tool_call_loop", RuleVersion: 1, Calls: 30, CallIDs: []uint{11, 12}, Details: map[string]any{"tool": "Bash", "turn_id": "p1", "sub_agent": false},
		WastedTokens: 7, WastedCost: &cost, Currency: "USD", FirstCallAt: at, LastCallAt: at}
	assert.Equal(t, want, one.Data[0])
	assert.Nil(t, one.Data[1].WastedCost)
	assert.Equal(t, LedgerCoverage{5, 4}, one.LedgerCoverage)
	assert.True(t, one.UpdatedAt.Equal(at))
	get(http.StatusNotFound, f.api.listCodingSessionInsights, "9999", "", nil)
	get(http.StatusBadRequest, f.api.listCodingSessionInsights, "x", "", nil)

	var all LedgerInsightList
	get(http.StatusOK, f.api.listInsights, "", dates+"&page=2&page_size=1", &all)
	require.Len(t, all.Data, 1)
	assert.Equal(t, LedgerSessionInsight{LedgerInsight: want, CodingSessionID: &unit.ID, Session: LedgerCoverage{5, 4}, AppID: 1, AgentTypeID: "codex"}, all.Data[0])
	assert.Equal(t, CodingSessionPageMeta{TotalCount: 2, Page: 2, PageSize: 1}, all.Meta)
	assert.Equal(t, []LedgerInsightTotal{{Rule: "tool_call_loop", Insights: 1, WastedTokens: 3}, {Rule: "tool_call_loop", Currency: "USD", Insights: 1, WastedTokens: 7, WastedCost: 0.5}}, all.Totals)
	assert.Equal(t, LedgerCoverage{9, 8}, all.LedgerCoverage)
	all = LedgerInsightList{}
	get(http.StatusOK, f.api.listInsights, "", dates+"&rule=resent_tool_result", &all)
	assert.Equal(t, LedgerInsightList{Data: []LedgerSessionInsight{}, Meta: CodingSessionPageMeta{Page: 1, PageSize: 25}, Totals: []LedgerInsightTotal{}, LedgerCoverage: LedgerCoverage{9, 8}}, all)
	for _, query := range []string{"", dates + "&rule=x", dates + "&page_size=0", dates + "&team_id=x"} {
		get(http.StatusBadRequest, f.api.listInsights, "", query, nil)
	}
}
