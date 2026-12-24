package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

func TestLedgerTotals(t *testing.T) {
	f := newWorkspaceFixture(t)
	get := func(want int, query string) (out LedgerTotals) {
		t.Helper()
		c, w := f.ctx(nil, query)
		f.api.getLedgerTotals(c)
		require.Equal(t, want, w.Code, w.Body.String())
		if want == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		return out
	}
	const dates = "start_date=2026-12-01&end_date=2026-12-02&group_by="
	if !config.IsEnterprise() {
		get(http.StatusPaymentRequired, dates+"tool")
		return
	}
	require.NoError(t, models.EnsureStarterTaxonomy(f.db))
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	require.NoError(t, f.db.Create([]models.LedgerDailyRollup{
		{Day: day, AppID: 1, UserID: 2, AgentType: "codex", Currency: "USD", Calls: 3, CoveredCalls: 2},
		{Day: day, AppID: 1, UserID: 2, AgentType: "codex", Currency: "USD", CategoryID: contextledger.CategoryFileRead, Tool: "Read", LedgerAmounts: models.LedgerAmounts{CostNanos: 5e8, UncachedTokens: 7}},
	}).Error)

	got := get(http.StatusOK, dates+"agent_type")
	assert.Equal(t, LedgerCoverage{3, 2}, got.LedgerCoverage)
	require.Len(t, got.Data, 1)
	assert.Equal(t, LedgerTotalsRow{Key: "codex", Name: "codex", Coverage: &LedgerCoverage{3, 2}, Usage: []LedgerAmounts{{Currency: "USD", UncachedTokens: 7, Cost: 0.5}}}, got.Data[0])
	got = get(http.StatusOK, dates+"category&agent_type_id=codex&user_id=2&app_id=1&project_id=0&team_id=0")
	require.Len(t, got.Data, 1)
	assert.Equal(t, []string{"tool_result.file_read", "File contents"}, []string{got.Data[0].Key, got.Data[0].Name})
	assert.Nil(t, got.Data[0].Coverage)
	got = get(http.StatusOK, dates+"tool")
	require.Len(t, got.Data, 1)
	assert.Equal(t, "Read", got.Data[0].Key)
	assert.Equal(t, LedgerTotals{GroupBy: "tool", Data: []LedgerTotalsRow{}}, get(http.StatusOK, dates+"tool&user_id=3"))

	for _, query := range []string{"group_by=tool", dates, dates + "user", dates + "tool&user_id=x", dates + "tool&team_id=x", dates + "tool&agent_type_id=a%20b"} {
		get(http.StatusBadRequest, query)
	}
}
