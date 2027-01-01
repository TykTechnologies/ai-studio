package api

import (
	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// AgentSpanIntegrityAlertList is the integrity alerts of a span.
type AgentSpanIntegrityAlertList struct {
	Data []IntegrityAlertResponse `json:"data"`
	// TotalCount can be more than Data has. The list has no pages, so it has no
	// meta either.
	TotalCount int64 `json:"total_count"`
}

// listAgentSpanIntegrityAlerts godoc
// @Summary List the integrity alerts of a model call (Enterprise)
// @Description The alerts about a tool definition or instruction file that have this call recorded as the one in which a session had the version, the last seen first. One call is recorded for each session, so an empty list does not say that this call had no such version. Needs permission to read agent-integrity as well as traces.
// @Tags agent-tracing
// @Produce json
// @Param span_id path string true "Span id (16 lowercase hex)"
// @Param app_id query int true "App the span belongs to (ids are unique per App)"
// @Success 200 {object} AgentSpanIntegrityAlertList
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /agent-tracing/spans/{span_id}/integrity-alerts [get]
func (a *API) listAgentSpanIntegrityAlerts(c *gin.Context) {
	if !mayAlsoRead(c, authz.Read("agent-integrity")) {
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
	rows, total, err := a.traceLinks().SpanAlerts(c.Request.Context(), agentTracingViewer(c), appID, id, maxTraceLinks)
	out := AgentSpanIntegrityAlertList{TotalCount: total}
	if err == nil {
		out.Data, err = a.integrityAlertResponses(c, rows)
	}
	respondAgentTracing(c, out, err)
}
