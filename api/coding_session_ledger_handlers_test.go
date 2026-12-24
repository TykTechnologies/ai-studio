package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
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
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

func TestCodingSessionLedger(t *testing.T) {
	f := newWorkspaceFixture(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	app, user := codingSessionCalls(t, f, at)
	var units []models.WorkUnit
	require.NoError(t, f.db.Order("id").Find(&units).Error)
	ids := map[string]uint{}
	for _, u := range units {
		if u.UserID != 0 {
			ids[u.ExternalKey] = u.ID
		}
	}
	require.Len(t, ids, 2)
	var records []models.LLMChatRecord
	require.NoError(t, f.db.Order("id").Find(&records).Error)
	require.Len(t, records, 4)

	analyticsOnly := authz.GlobalGrants(authz.NewSet(authz.Read("analytics")))
	get := func(want int, h gin.HandlerFunc, id string, callID uint, query string, out any) {
		t.Helper()
		c, w := f.ctx(&analyticsOnly, query)
		c.Params = gin.Params{{Key: "id", Value: id}, {Key: "call_id", Value: uintStr(callID)}}
		h(c)
		require.Equal(t, want, w.Code, w.Body.String())
		if want == http.StatusOK {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
			assert.NotContains(t, w.Body.String(), `"main"`, "the client's session id needs another permission")
		}
	}
	main, sub := uintStr(ids["main"]), uintStr(ids["sub"])
	handlers := []gin.HandlerFunc{f.api.getCodingSessionBreakdown, f.api.listCodingSessionTurns, f.api.getCodingSessionCallBreakdown, f.api.listCodingSessionToolCalls}
	if !config.IsEnterprise() {
		for _, h := range handlers {
			get(http.StatusPaymentRequired, h, main, records[0].ID, "", nil)
		}
		return
	}
	for _, h := range handlers {
		get(http.StatusNotFound, h, "9999", records[0].ID, "", nil)
		get(http.StatusBadRequest, h, "x", records[0].ID, "", nil)
	}
	require.NoError(t, models.EnsureStarterTaxonomy(f.db))

	// Nothing is known of it yet.
	var whole CodingSessionBreakdownResponse
	get(http.StatusOK, f.api.getCodingSessionBreakdown, main, 0, "", &whole)
	assert.Equal(t, CodingSessionBreakdown{LedgerCoverage: LedgerCoverage{Calls: 2}, Usage: []LedgerUsageRow{}}, whole.Data)

	// The second call has a tool result of 30 tokens and an answer of 10.
	id := []byte("0123456789abcdef")
	call := models.LedgerCall{CallID: id, StaticCallID: id, CalledAt: records[1].TimeStamp.UTC(), RequestID: "req-1", AppID: app.ID, UserID: user.ID, SessionID: "main",
		Vendor: "anthropic", Model: "m", WireFormat: "anthropic", MessageBlocks: 1, UncachedTokens: 30, OutputTokens: 10,
		StaticSet: id, StaticDigest: id, ChainHash: id, SettingsDigest: id, TaxonomyVersionID: 1}
	require.NoError(t, f.db.Create(&call).Error)
	require.NoError(t, f.db.Create(&[]models.LedgerBlock{
		{CallID: id, CalledAt: call.CalledAt, Part: contextledger.PartInput, Kind: contextledger.KindToolResult, Name: "mcp__jira__search", Fingerprint: id, ChainHash: id, ToolRef: id[:8],
			Bytes: 100, Tokens: 30, CategoryID: contextledger.CategoryMCPResult, Source: contextledger.SourceModel, Confidence: new(float32(0.7))},
		{CallID: id, CalledAt: call.CalledAt, Part: contextledger.PartOutput, Kind: contextledger.KindText, Fingerprint: id, Bytes: 20, Tokens: 10, CategoryID: contextledger.CategoryAnswer, Source: contextledger.SourceRule},
	}).Error)

	var one CodingSessionCallBreakdownResponse
	get(http.StatusOK, f.api.getCodingSessionCallBreakdown, main, records[1].ID, "", &one)
	assert.True(t, one.Data.Covered)
	require.Len(t, one.Data.Usage, 2)
	result, answer := one.Data.Usage[0], one.Data.Usage[1]
	assert.Equal(t, []string{"tool_result.mcp", "MCP results", "jira", "USD"}, []string{result.Category, result.CategoryName, result.Tool, result.Currency})
	assert.EqualValues(t, 30, result.UncachedTokens)
	assert.InDelta(t, 0.1875, result.Cost, 1e-9, "30 of 30 + 5 times 10")
	assert.InDelta(t, 0.3125, answer.Cost, 1e-9)
	byRule := LedgerClassification{Source: "rule", TaxonomyVersionID: 1, TaxonomyName: "Coding", TaxonomyVersion: 1}
	byModel := byRule
	byModel.Source, byModel.MinConfidence, byModel.MaxConfidence = "model", new(float32(0.7)), new(float32(0.7))
	assert.Equal(t, []LedgerClassification{byModel}, result.ClassifiedBy)
	assert.Equal(t, []LedgerClassification{byRule}, answer.ClassifiedBy)

	get(http.StatusOK, f.api.getCodingSessionCallBreakdown, main, records[0].ID, "", &one)
	assert.False(t, one.Data.Covered)
	assert.Nil(t, one.Data.RawExpiredOn)
	assert.Empty(t, one.Data.Usage)
	get(http.StatusOK, f.api.getCodingSessionCallBreakdown, main, records[2].ID, "", &one) // of the session it started
	get(http.StatusNotFound, f.api.getCodingSessionCallBreakdown, sub, records[0].ID, "", nil)
	get(http.StatusNotFound, f.api.getCodingSessionCallBreakdown, main, records[3].ID, "", nil) // another person's

	var tools CodingSessionToolCallList
	get(http.StatusOK, f.api.listCodingSessionToolCalls, main, 0, "", &tools)
	assert.Equal(t, LedgerCoverage{Calls: 2, CoveredCalls: 1}, tools.LedgerCoverage)
	assert.Equal(t, CodingSessionPageMeta{TotalCount: 1, Page: 1, PageSize: 25}, tools.Meta)
	require.Len(t, tools.Data, 1)
	assert.Equal(t, records[1].ID, *tools.Data[0].CallID)
	assert.Equal(t, []string{"mcp__jira__search", "jira", "MCP results"}, []string{tools.Data[0].Tool, tools.Data[0].MCPServer, tools.Data[0].CategoryName})
	require.Len(t, tools.Data[0].Costs, 1)
	assert.InDelta(t, 0.1875, tools.Data[0].Costs[0].FirstCost, 1e-9)
	assert.Zero(t, tools.Data[0].Costs[0].CarriedCost)
	assert.Nil(t, tools.Data[0].ScreeningHits, "needs another permission")

	// What a guardrail flagged, for those who may read compliance events.
	require.NoError(t, f.db.Create(&models.ComplianceEvent{AppID: app.ID, FilterName: "guard", EventType: "guardrail.injection", Severity: "warning", TimeStamp: at,
		Metadata: `{"action":"quarantine","request_id":"req-1","tool_refs":["` + hex.EncodeToString(id[:8]) + `"],"segments":[{"excerpt":"SECRET"}]}`}).Error)
	screening := authz.GlobalGrants(authz.NewSet(authz.Read("analytics"), authz.Read("compliance")))
	for _, tt := range []struct {
		grants  authz.Grants
		handler gin.HandlerFunc
		query   string
		want    int
		out     any
	}{
		{analyticsOnly, f.api.listCodingSessionScreeningHits, "", http.StatusForbidden, nil},
		{screening, f.api.listCodingSessionScreeningHits, "page_size=0", http.StatusBadRequest, nil},
		{screening, f.api.listCodingSessionScreeningHits, "", http.StatusOK, &CodingSessionScreeningHitList{}},
		{screening, f.api.listCodingSessionScreeningHits, "page=2", http.StatusOK, &CodingSessionScreeningHitList{}},
		{screening, f.api.listCodingSessionToolCalls, "", http.StatusOK, &CodingSessionToolCallList{}},
	} {
		c, w := f.ctx(&tt.grants, tt.query)
		c.Params = gin.Params{{Key: "id", Value: main}}
		tt.handler(c)
		require.Equal(t, tt.want, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "SECRET")
		if tt.out == nil {
			continue
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), tt.out))
		switch got := tt.out.(type) {
		case *CodingSessionScreeningHitList:
			assert.EqualValues(t, 1, got.Meta.TotalCount)
			if tt.query != "" {
				assert.Empty(t, got.Data)
				continue
			}
			require.Len(t, got.Data, 1)
			hit := got.Data[0]
			assert.Equal(t, []string{"guard", "guardrail.injection", "warning", "quarantine", "mcp__jira__search"}, []string{hit.Filter, hit.EventType, hit.Severity, hit.Action, hit.Tool})
			assert.EqualValues(t, 1, hit.Requests)
			require.NotNil(t, hit.ToolCall)
			assert.Equal(t, records[1].ID, *hit.ToolCall.CallID)
			assert.Equal(t, "jira", hit.ToolCall.MCPServer)
		case *CodingSessionToolCallList:
			assert.Equal(t, 1, *got.Data[0].ScreeningHits)
		}
	}

	// Its rollups, with the raw rows gone.
	usage := []models.LedgerUsage{
		{CategoryID: contextledger.CategoryMCPResult, Tool: "jira", Model: "m", Currency: "USD", LedgerAmounts: models.LedgerAmounts{CostNanos: 1e9}},
		{CategoryID: contextledger.CategoryMCPResult, Tool: "wiki", Model: "n", Currency: "USD", LedgerAmounts: models.LedgerAmounts{CostNanos: 2e9}}}
	totals := models.LedgerTotals{Calls: 2, CoveredCalls: 1, Currency: "USD", Usage: usage}
	expired := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	require.NoError(t, f.db.Create(&models.LedgerSessionRollup{AppID: app.ID, UserID: user.ID, SessionID: "main", StartedAt: at, EndedAt: at, Turns: 2, LedgerTotals: totals,
		RawExpiredOn: &expired, UpdatedAt: at}).Error)
	for _, turn := range []string{"t1", "t2"} {
		require.NoError(t, f.db.Create(&models.LedgerTurnRollup{AppID: app.ID, UserID: user.ID, SessionID: "main", TurnID: turn, StartedAt: at, EndedAt: at, LedgerTotals: totals}).Error)
	}
	get(http.StatusOK, f.api.getCodingSessionBreakdown, main, 0, "", &whole)
	assert.Equal(t, "2026-12-20", *whole.Data.RawExpiredOn)
	assert.EqualValues(t, 2, whole.Data.Turns)
	assert.True(t, whole.Data.UpdatedAt.Equal(at))
	require.Len(t, whole.Data.Usage, 2, "by tool")
	assert.InDelta(t, 2, whole.Data.Usage[1].Cost, 1e-9)

	var turns CodingSessionTurnList
	get(http.StatusOK, f.api.listCodingSessionTurns, main, 0, "page=2&page_size=1", &turns)
	assert.Equal(t, CodingSessionPageMeta{TotalCount: 2, Page: 2, PageSize: 1}, turns.Meta)
	assert.Equal(t, LedgerCoverage{Calls: 2, CoveredCalls: 1}, turns.LedgerCoverage)
	assert.Nil(t, turns.KeptFrom)
	require.Len(t, turns.Data, 1)
	assert.Equal(t, "t2", turns.Data[0].TurnID)
	require.Len(t, turns.Data[0].Usage, 1, "not by tool")
	assert.InDelta(t, 3, turns.Data[0].Usage[0].Cost, 1e-9)
	require.NoError(t, f.db.Model(&models.WorkUnit{}).Where("id = ?", ids["main"]).Update("started_at", at.AddDate(0, -4, 0)).Error)
	get(http.StatusOK, f.api.listCodingSessionTurns, main, 0, "", &turns)
	require.NotNil(t, turns.KeptFrom)

	tools, one = CodingSessionToolCallList{}, CodingSessionCallBreakdownResponse{}
	get(http.StatusOK, f.api.listCodingSessionToolCalls, main, 0, "", &tools)
	assert.Equal(t, "2026-12-20", *tools.RawExpiredOn)
	assert.Empty(t, tools.Data)
	get(http.StatusOK, f.api.getCodingSessionCallBreakdown, main, records[1].ID, "", &one)
	assert.Equal(t, "2026-12-20", *one.Data.RawExpiredOn)
	for _, h := range []gin.HandlerFunc{f.api.listCodingSessionTurns, f.api.listCodingSessionToolCalls} {
		get(http.StatusBadRequest, h, main, 0, "page_size="+strings.Repeat("1", 3), nil)
	}
}

func TestLedgerReadError_Busy(t *testing.T) {
	f := newWorkspaceFixture(t)
	c, w := f.ctx(nil, "")
	ledgerReadError(c, fmt.Errorf("read: %w", ledger.ErrBusy))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "Try again")
}

// Nobody reads the answer, and it is no failure to log.
func TestLedgerReadError_ClientGone(t *testing.T) {
	f := newWorkspaceFixture(t)
	c, w := f.ctx(nil, "")
	ctx, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	cancel()
	ledgerReadError(c, fmt.Errorf("read: %w", ctx.Err()))
	assert.Equal(t, 499, c.Writer.Status())
	assert.Empty(t, w.Body.String())
}
