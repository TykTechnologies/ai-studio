package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ContextCostMissingReason says why the context cost of a tool step is not known.
type ContextCostMissingReason string

const (
	ContextCostNoToolCallID    ContextCostMissingReason = "no_tool_call_id"   // the step has no id of the vendor's
	ContextCostNoCodingSession ContextCostMissingReason = "no_coding_session" // or it was not found
	ContextCostLedgerOff       ContextCostMissingReason = "ledger_off"        // now, and no call of the session is covered
	ContextCostNotCovered      ContextCostMissingReason = "not_covered"       // no call of the session is
	ContextCostExpired         ContextCostMissingReason = "expired"
	ContextCostNoResult        ContextCostMissingReason = "no_result" // the calls that are covered did not send it
)

// AgentSpanContextCost is what the result of a tool step cost in the context of
// its coding session.
type AgentSpanContextCost struct {
	// Data has the rows that /analytics/coding-sessions/{id}/tool-calls has for the
	// tool call, without screening_hits. There are several when the result came
	// again in another place, as after a compaction.
	Data []CodingSessionToolCall `json:"data"`
	// MissingReason is only there when Data is empty.
	MissingReason ContextCostMissingReason `json:"missing_reason,omitempty" swaggertype:"string" enums:"no_tool_call_id,no_coding_session,ledger_off,not_covered,expired,no_result"`
	// RawExpiredOn is the day (YYYY-MM-DD) since when the session's tool calls are
	// gone, null while they are there.
	RawExpiredOn *string `json:"raw_expired_on"`
}

// getAgentSpanContextCost godoc
// @Summary Get what a tool step's result cost in context (Enterprise)
// @Description Size and cost of a tool result in the coding-agent session that asked for the tool: in the call that first sent it, and in the later calls that sent it again. The figures are those of /analytics/coding-sessions/{id}/tool-calls, from the context ledger, which covers edge traffic only. missing_reason says why there are none: no_tool_call_id, no_coding_session, ledger_off (now), not_covered, expired or no_result. Needs permission to read analytics as well as traces.
// @Tags agent-tracing
// @Produce json
// @Param span_id path string true "Span id of a tool step (16 lowercase hex)"
// @Param app_id query int true "App the span belongs to (ids are unique per App)"
// @Success 200 {object} AgentSpanContextCost
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "Tracing is off, or busy: then try again after the seconds in Retry-After"
// @Router /agent-tracing/spans/{span_id}/context-cost [get]
func (a *API) getAgentSpanContextCost(c *gin.Context) {
	if !mayAlsoRead(c, authz.Read("analytics")) {
		return
	}
	id, ok := hexIDParam(c, "span_id", 8)
	if !ok {
		return
	}
	appID, ok := appIDQuery(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	step, err := a.traceLinks().ToolStepSession(ctx, agentTracingViewer(c), appID, id)
	if err != nil && ctx.Err() != nil {
		c.Status(499) // the client has gone, as when the user is at the next step
		return
	}
	if err != nil {
		respondAgentTracing(c, nil, err)
		return
	}
	out, err := spanContextCost(ctx, a.service.DB.WithContext(ctx), step)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func spanContextCost(ctx context.Context, db *gorm.DB, step agenttracing.ToolStep) (AgentSpanContextCost, error) {
	out := AgentSpanContextCost{Data: []CodingSessionToolCall{}}
	missing := func(reason ContextCostMissingReason) (AgentSpanContextCost, error) {
		out.MissingReason = reason
		return out, nil
	}
	if len(step.ToolCallIDs) == 0 {
		return missing(ContextCostNoToolCallID)
	}
	if step.Session == nil {
		return missing(ContextCostNoCodingSession)
	}
	found, err := ledger.ReadToolCall(ctx, db, *step.Session, step.ToolCallIDs)
	if err != nil {
		return out, err
	}
	switch {
	case found.RawExpiredOn != nil:
		out.RawExpiredOn = dateOrNull(found.RawExpiredOn)
		return missing(ContextCostExpired)
	case found.CoveredCalls == 0:
		on, err := models.LedgerEnabled(db)
		if err != nil {
			return out, err
		}
		if !on {
			return missing(ContextCostLedgerOff)
		}
		return missing(ContextCostNotCovered)
	case len(found.Page) == 0:
		return missing(ContextCostNoResult)
	}
	names, err := ledger.CategoryNames(ctx, db, found.TaxonomyVersionID)
	if err != nil {
		return out, err
	}
	for _, t := range found.Page {
		out.Data = append(out.Data, toolCallRow(t, names))
	}
	return out, nil
}
