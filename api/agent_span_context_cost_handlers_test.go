package api

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const stepID = "00000000000000aa"

// contextCostFixture has a trace whose first model call asked for the tool call
// toolu_1, with the step for it.
type contextCostFixture struct {
	*traceLinkFixture
	key *contextledger.Key
}

func newContextCostFixture(t *testing.T, db *gorm.DB) *contextCostFixture {
	t.Helper()
	api, _, _ := setupAuthzAPIOn(t, db)
	f := &contextCostFixture{traceLinkFixture: traceLinkFixtureOf(t, workspaceFixtureOf(t, api))}
	f.trace(1, 2, 3)
	f.step(stepID, f.app.ID, "inferred_client_tool", "toolu_1")
	require.NoError(t, models.EnsureStarterTaxonomy(f.db))
	id, _, err := models.CurrentLedgerKey(f.db)
	require.NoError(t, err)
	keys, err := models.LedgerKeys(f.db)
	require.NoError(t, err)
	f.key = keys[int32(id)]
	require.NotNil(t, f.key)
	require.NoError(t, f.db.Save(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 3}).Error)
	if db.Name() == "postgres" {
		ledgerPartitions(t, db)
	}
	return f
}

type leading struct{}

func (leading) IsLeader() bool          { return true }
func (leading) OnLeading(func()) func() { return func() {} }

// ledgerPartitions gives the raw tables partitions from yesterday on.
func ledgerPartitions(t *testing.T, db *gorm.DB) {
	t.Helper()
	m, err := partition.New(db, leading{})
	require.NoError(t, err)
	for _, table := range []string{"ledger_calls", "ledger_blocks"} {
		require.NoError(t, m.Register(partition.Table{Name: table, Granularity: partition.Day,
			Retention: func(context.Context) (int, error) { return 3, nil }}))
	}
	require.NoError(t, m.Pass(context.Background()))
}

func (f *contextCostFixture) step(id string, app uint, kind string, toolCalls ...string) {
	f.t.Helper()
	span, err := hex.DecodeString(id)
	require.NoError(f.t, err)
	require.NoError(f.t, f.db.Create(&models.AgentTraceSpan{AppID: app, SpanID: span, TraceID: make([]byte, 16), SessionID: testSessionID, ToolCallIDs: toolCalls,
		ParentSpanID: []byte{7: 1}, Kind: kind, Name: "tool", StartTime: time.Now().UTC(), Status: "ok", ContentState: "off"}).Error)
}

// result is a ledger call of the App and session with the result of a tool call.
func (f *contextCostFixture) result(app uint, session, toolCall string, n byte, tokens int64) {
	f.t.Helper()
	id := append([]byte("0123456789abcde"), n)
	ref := f.key.ToolRef(toolCall)
	rec := f.calls[1]
	rec.ID, rec.AppID, rec.SessionID, rec.RequestID, rec.TimeStamp = 0, app, session, fmt.Sprint("ledger-", n), rec.TimeStamp.Add(time.Duration(n)*time.Second)
	require.NoError(f.t, f.db.Create(&rec).Error)
	call := models.LedgerCall{CallID: id, StaticCallID: id, CalledAt: rec.TimeStamp.UTC(), RequestID: rec.RequestID, AppID: app, UserID: f.main.UserID,
		SessionID: session, KeyID: int32(f.key.ID()), Vendor: "anthropic", Model: "m", WireFormat: "anthropic", MessageBlocks: 1, UncachedTokens: tokens, OutputTokens: 10,
		StaticSet: id, StaticDigest: id, ChainHash: id, SettingsDigest: id, TaxonomyVersionID: 1}
	require.NoError(f.t, f.db.Create(&call).Error)
	require.NoError(f.t, f.db.Create(&models.LedgerBlock{CallID: id, CalledAt: call.CalledAt, Part: contextledger.PartInput, Kind: contextledger.KindToolResult,
		Name: "Bash", Fingerprint: id, ChainHash: id, ToolRef: ref[:], Bytes: 100, Tokens: int(tokens), CategoryID: contextledger.CategoryMCPResult, Source: contextledger.SourceRule}).Error)
}

func (f *contextCostFixture) cost(id string, app uint) (AgentSpanContextCost, string) {
	f.t.Helper()
	var out AgentSpanContextCost
	code, body := f.get(f.api.getAgentSpanContextCost, f.both, gin.Params{{Key: "span_id", Value: id}}, "app_id="+uintStr(app), &out)
	require.Equal(f.t, http.StatusOK, code, body)
	return out, body
}

func (f *contextCostFixture) missing(want ContextCostMissingReason) {
	f.t.Helper()
	got, _ := f.cost(stepID, f.app.ID)
	assert.Empty(f.t, got.Data)
	assert.Equal(f.t, want, got.MissingReason)
}

// The step has the figures that the Tool calls tab has for the tool call, and no
// other tool call's, nor another App's with the same id.
func TestAgentSpanContextCost(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f := newContextCostFixture(t, db)
		f.result(f.app.ID, "main", "toolu_1", 1, 30)
		f.result(f.app.ID, "main", "toolu_2", 2, 50)
		f.result(f.app.ID+1, "main", "toolu_1", 3, 70)
		f.result(f.app.ID, "other", "toolu_1", 4, 90)

		got, body := f.cost(stepID, f.app.ID)
		require.Len(t, got.Data, 1)
		assert.Empty(t, got.MissingReason)
		assert.EqualValues(t, 30, got.Data[0].Tokens)
		assert.Equal(t, "Bash", got.Data[0].Tool)
		ref := f.key.ToolRef("toolu_1")
		assert.NotContains(t, body, hex.EncodeToString(ref[:]))
		assert.NotContains(t, body, `"main"`)

		if config.IsEnterprise() {
			var tab CodingSessionToolCallList
			code, text := f.get(f.api.listCodingSessionToolCalls, f.only, f.id(f.main.ID), "", &tab)
			require.Equal(t, http.StatusOK, code, text)
			require.Len(t, tab.Data, 2)
			assert.Contains(t, tab.Data, got.Data[0], "the same figures")
		}

		// Another App's span with the same id is another step.
		f.step(stepID, f.app.ID+1, "inferred_client_tool", "toolu_1")
		got, _ = f.cost(stepID, f.app.ID+1)
		assert.Empty(t, got.Data)
		assert.Equal(t, ContextCostNoCodingSession, got.MissingReason)

		// A tool call that the gateway ran, whose parent is not the call that asked.
		f.step("00000000000000ab", f.app.ID, "tool_call", "toolu_2")
		require.NoError(t, f.db.Model(&models.AgentTraceSpan{}).Where("span_id = ?", []byte{7: 0xab}).Update("parent_span_id", []byte{7: 0x77}).Error)
		require.NoError(t, f.db.Create(&models.AgentTraceSpanLink{AppID: f.app.ID, SpanID: []byte{7: 0xab}, SpanStart: time.Now(), LinkedTraceID: make([]byte, 16),
			LinkedSpanID: []byte{7: 1}, LinkType: "caused_by", Confidence: "exact", Rule: "tool_call_id"}).Error)
		got, _ = f.cost("00000000000000ab", f.app.ID)
		require.Len(t, got.Data, 1)
		assert.EqualValues(t, 50, got.Data[0].Tokens)
	})
}

func TestAgentSpanContextCost_MissingReasons(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f := newContextCostFixture(t, db)
		// The ledger is on, but has no call of the session: those of the embedded
		// gateway, for one.
		f.missing(ContextCostNotCovered)
		require.NoError(t, f.db.Model(&models.LedgerSettings{ID: 1}).Update("enabled", false).Error)
		f.missing(ContextCostLedgerOff)

		// Switched off, with calls from before.
		f.result(f.app.ID, "main", "toolu_2", 1, 30)
		f.missing(ContextCostNoResult)
		f.result(f.app.ID, "main", "toolu_1", 2, 30)
		got, _ := f.cost(stepID, f.app.ID)
		assert.Len(t, got.Data, 1)

		expired := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		require.NoError(t, f.db.Create(&models.LedgerSessionRollup{AppID: f.app.ID, UserID: f.main.UserID, SessionID: "main", StartedAt: expired, EndedAt: expired,
			RawExpiredOn: &expired, UpdatedAt: expired}).Error)
		got, _ = f.cost(stepID, f.app.ID)
		assert.Empty(t, got.Data)
		assert.Equal(t, ContextCostExpired, got.MissingReason)
		assert.Equal(t, "2026-12-20", *got.RawExpiredOn)

		f.step("00000000000000ac", f.app.ID, "tool_call")
		got, _ = f.cost("00000000000000ac", f.app.ID)
		assert.Equal(t, ContextCostNoToolCallID, got.MissingReason)

		require.NoError(t, f.db.Where("1 = 1").Delete(&models.WorkUnit{}).Error)
		f.missing(ContextCostNoCodingSession)
	})
}

func TestAgentSpanContextCost_Refusals(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f := newContextCostFixture(t, db)
		f.result(f.app.ID, "main", "toolu_1", 1, 30)
		app := "app_id=" + uintStr(f.app.ID)
		tracesOnly := authz.GlobalGrants(authz.NewSet(authz.Read("traces")))
		for _, c := range []struct {
			name, span, query string
			grants            authz.Grants
			want              int
		}{
			{"no analytics", stepID, app, tracesOnly, http.StatusForbidden},
			{"no app", stepID, "", f.both, http.StatusBadRequest},
			{"another app", stepID, "app_id=9999", f.both, http.StatusNotFound},
			{"no such span", "00000000000000ff", app, f.both, http.StatusNotFound},
			{"bad span", "x", app, f.both, http.StatusBadRequest},
			{"a model call", "0000000000000001", app, f.both, http.StatusBadRequest},
		} {
			code, body := f.get(f.api.getAgentSpanContextCost, c.grants, gin.Params{{Key: "span_id", Value: c.span}}, c.query, nil)
			assert.Equal(t, c.want, code, "%s: %s", c.name, body)
		}
		e, ok := f.api.routePerms["GET /api/v1/agent-tracing/spans/:span_id/context-cost"]
		require.True(t, ok)
		assert.Equal(t, authz.Read("traces"), e.perm)

		gone, w := f.ctx(&f.both, app)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		gone.Request = gone.Request.WithContext(ctx)
		gone.Params = gin.Params{{Key: "span_id", Value: stepID}}
		f.api.getAgentSpanContextCost(gone)
		gone.Writer.WriteHeaderNow()
		assert.Equal(t, 499, w.Code)

		f.api.service.AgentTracing = &stoppedTracing{}
		code, _ := f.get(f.api.getAgentSpanContextCost, f.both, gin.Params{{Key: "span_id", Value: stepID}}, app, nil)
		assert.Equal(t, http.StatusServiceUnavailable, code)
		if !agenttracing.IsEnterpriseAvailable() {
			f.api.service.AgentTracing = nil
			code, _ = f.get(f.api.getAgentSpanContextCost, f.both, gin.Params{{Key: "span_id", Value: stepID}}, app, nil)
			assert.Equal(t, http.StatusPaymentRequired, code)
		}
	})
}
