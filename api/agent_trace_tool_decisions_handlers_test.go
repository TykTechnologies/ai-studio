package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// The matching has its tests in services/agenttracing.
func TestAgentTraceToolDecisions(t *testing.T) {
	f := newTraceLinkFixture(t)
	f.trace(1, 2)
	const turn = "11111111-1111-4111-8111-111111111111"
	require.NoError(t, f.db.Model(&models.AgentTraceSpan{}).Where("session_id = ?", testSessionID).
		Updates(map[string]any{"user_id": f.main.UserID, "client_turn_id": turn}).Error)
	require.NoError(t, f.db.Create(&models.AgentTraceSpan{AppID: f.app.ID, SpanID: []byte{7: 0xaa}, TraceID: make([]byte, 16), SessionID: testSessionID,
		ToolCallIDs: []string{"toolu_secret"}, ParentSpanID: []byte{7: 1}, Kind: "inferred_client_tool", Name: "tool", StartTime: time.Now().UTC(),
		Status: "ok", ContentState: "off"}).Error)
	at := time.Now().UTC().Truncate(time.Second)
	for i, d := range []models.ToolDecision{
		{ToolCallID: "toolu_secret", TurnID: turn, MCPServer: "files", Tool: "read", ToolKind: "mcp", PackID: "eng", PackVersion: "3", RuleID: "no-files", Outcome: "deny", Mode: "enforce"},
		{TurnID: turn, ToolKind: "shell", RuleID: "rm", Outcome: "ask", Mode: "log_only", Gap: "rollback"},
		{ToolKind: "shell", Outcome: "deny", Mode: "enforce"},
	} {
		d.DecisionID, d.DecidedAt, d.ReceivedAt = "decision-"+uintStr(uint(i)), at.Add(time.Duration(i)*time.Second), at
		d.AppID, d.UserID, d.SessionID, d.AgentType = f.app.ID, f.main.UserID, "main", "acme_bot"
		require.NoError(t, f.db.Create(&d).Error)
	}
	params := gin.Params{{Key: "session_id", Value: testSessionID}}
	grants := authz.GlobalGrants(authz.NewSet(authz.Read("traces"), authz.Read("tool-decisions")))

	var out AgentTraceToolDecisionList
	code, body := f.get(f.api.listAgentTraceToolDecisions, grants, params, "", &out)
	require.Equal(t, http.StatusOK, code, body)
	step, trace := "00000000000000aa", "00000000000000000000000000000000"
	assert.Equal(t, AgentTraceToolDecisionList{Data: []AgentTraceToolDecision{
		{Match: agenttracing.DecisionAtStep, SpanID: &step, TraceID: &trace, DecidedAt: at, AgentType: "acme_bot", ToolKind: "mcp", MCPServer: "files", Tool: "read",
			PackID: "eng", PackVersion: "3", RuleID: "no-files", Outcome: "deny", Mode: "enforce"},
		{Match: agenttracing.DecisionInTurn, TraceID: &trace, DecidedAt: at.Add(time.Second), AgentType: "acme_bot", ToolKind: "shell", RuleID: "rm", Outcome: "ask",
			Mode: "log_only", Gap: "rollback"},
		{Match: agenttracing.DecisionInSession, DecidedAt: at.Add(2 * time.Second), AgentType: "acme_bot", ToolKind: "shell", Outcome: "deny", Mode: "enforce"},
	}}, out)

	// It says neither whose the decisions are nor which sessions they are of.
	var raw struct{ Data []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(body), &raw))
	for _, d := range raw.Data {
		for _, key := range []string{"user_id", "user_name", "user_email", "project_id", "app_id", "session_id", "coding_session_id", "decision_id", "tool_call_id", "turn_id"} {
			assert.NotContains(t, d, key)
		}
	}
	for _, secret := range []string{"toolu_secret", turn, "Dev", "dev@example.com", `"main"`, "decision-"} {
		assert.NotContains(t, body, secret)
	}

	for name, g := range map[string]authz.Permission{"traces": authz.Read("traces"), "analytics": authz.Read("analytics")} {
		code, body := f.get(f.api.listAgentTraceToolDecisions, authz.GlobalGrants(authz.NewSet(g)), params, "", nil)
		assert.Equal(t, http.StatusForbidden, code, name)
		assert.Contains(t, body, "tool-decisions:read", name)
		assert.NotContains(t, body, "no-files", name)
	}
	e, ok := f.api.routePerms["GET /api/v1/agent-tracing/sessions/:session_id/tool-decisions"]
	require.True(t, ok)
	assert.Equal(t, authz.Read("traces"), e.perm)

	code, _ = f.get(f.api.listAgentTraceToolDecisions, grants, gin.Params{{Key: "session_id", Value: "x"}}, "", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = f.get(f.api.listAgentTraceToolDecisions, grants, gin.Params{{Key: "session_id", Value: "0192a4c8-7f00-7000-8000-0000000000ff"}}, "", nil)
	assert.Equal(t, http.StatusNotFound, code)
	f.api.service.AgentTracing = &stoppedTracing{}
	code, _ = f.get(f.api.listAgentTraceToolDecisions, grants, params, "", nil)
	assert.Equal(t, http.StatusServiceUnavailable, code)
	if !agenttracing.IsEnterpriseAvailable() {
		f.api.service.AgentTracing = nil
		code, body = f.get(f.api.listAgentTraceToolDecisions, grants, params, "", nil)
		assert.Equal(t, http.StatusPaymentRequired, code)
		assert.NotContains(t, body, "Sign-in")
	}
}

func TestAgentTraceToolDecisions_Empty(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	f := traceLinkFixtureOf(t, workspaceFixtureOf(t, api))
	f.trace(1)
	w := apitest.PerformAuthRequest(api.router, "GET", "/api/v1/agent-tracing/sessions/"+testSessionID+"/tool-decisions", nil, admin.APIKey)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{"data":[],"has_more":false,"missing_reason":"not_found"}`, w.Body.String())
}
