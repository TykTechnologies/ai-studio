package api

import (
	"context"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// AgentTraceToolDecision is what a tool rule decided about a call in an agent
// trace. It names neither the user nor the client's or the coding session, which
// the caller may not be allowed to read.
type AgentTraceToolDecision struct {
	// Match says how near the decision could be placed: at the step with its tool
	// call ID, in the turn with its turn ID, or only in the same coding session.
	Match agenttracing.DecisionMatch `json:"match" swaggertype:"string" enums:"step,turn,session"`
	// SpanID is the step, null for the other two.
	SpanID *string `json:"span_id"`
	// TraceID is the turn, null when only the session matches.
	TraceID *string `json:"trace_id"`

	DecidedAt time.Time `json:"decided_at"` // by the client's clock
	AgentType string    `json:"agent_type"`
	ToolKind  string    `json:"tool_kind"`
	MCPServer string    `json:"mcp_server"`
	Tool      string    `json:"tool"`
	// The rule that matched, all "" when none did.
	PackID      string `json:"pack_id"`
	PackVersion string `json:"pack_version"`
	RuleID      string `json:"rule_id"`
	Outcome     string `json:"outcome" enums:"deny,ask"`
	// Mode log_only means that the outcome was not applied.
	Mode string `json:"mode" enums:"enforce,log_only"`
	// Gap says why the rules could not decide in full, "" when they could.
	Gap string `json:"gap"`
}

// AgentTraceToolDecisionList is the tool decisions of a trace session.
type AgentTraceToolDecisionList struct {
	Data []AgentTraceToolDecision `json:"data"`
	// HasMore is set when there are more: Data has the latest 500.
	// It is not about coding sessions: only the newest 100 are searched.
	HasMore bool `json:"has_more"`
	// MissingReason is only there when Data is empty. None of its values says that
	// tool rules decided nothing. no_coding_session can also be because usage
	// records were deleted.
	MissingReason agenttracing.NoDecisionsReason `json:"missing_reason,omitempty" swaggertype:"string" enums:"no_coding_session,no_user,not_found"`
}

// listAgentTraceToolDecisions godoc
// @Summary List what tool rules decided in an agent session (Enterprise)
// @Description What tool rules denied or asked about in the coding sessions of the trace, or would have (mode log_only), oldest first. match says how near a decision could be placed: step (the step has its tool call ID), turn (the turn has its turn ID) or session (only the coding session is the same). Decisions match by the IDs that the client reported, within one App, user, session and agent type, never by time. These IDs are no proof. Only the newest 100 coding sessions of the trace are searched, and has_more does not say that there are others. missing_reason says why there are none: no_coding_session (no stored call of the trace is one of a coding session), no_user (the model calls name no signed-in user, as usually with an App key instead of the developer's sign-in) or not_found. Needs permission to read tool decisions as well as traces.
// @Tags agent-tracing
// @Produce json
// @Param session_id path string true "Session id (UUID)"
// @Success 200 {object} AgentTraceToolDecisionList
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /agent-tracing/sessions/{session_id}/tool-decisions [get]
func (a *API) listAgentTraceToolDecisions(c *gin.Context) {
	if !mayAlsoRead(c, authz.Read("tool-decisions")) {
		return
	}
	id, ok := sessionIDParam(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), decisionsTimeout)
	defer cancel()
	found, err := a.traceLinks().ToolDecisions(ctx, agentTracingViewer(c), id)
	if err != nil && ctx.Err() != nil {
		agentTracingError(c, http.StatusServiceUnavailable, "Service Unavailable", "The search for tool decisions took too long")
		return
	}
	out := AgentTraceToolDecisionList{Data: make([]AgentTraceToolDecision, len(found.Rows)), HasMore: found.More, MissingReason: found.Missing}
	for i, d := range found.Rows {
		out.Data[i] = AgentTraceToolDecision{Match: d.Match, SpanID: hexOrNull(d.SpanID), TraceID: hexOrNull(d.TraceID),
			DecidedAt: d.DecidedAt, AgentType: d.AgentType, ToolKind: d.ToolKind, MCPServer: d.MCPServer, Tool: d.Tool,
			PackID: d.PackID, PackVersion: d.PackVersion, RuleID: d.RuleID, Outcome: d.Outcome, Mode: d.Mode, Gap: d.Gap}
	}
	respondAgentTracing(c, out, err)
}

func hexOrNull(id []byte) *string {
	if id == nil {
		return nil
	}
	s := hex.EncodeToString(id)
	return &s
}
