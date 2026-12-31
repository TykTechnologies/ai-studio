package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// Links between coding sessions and agent traces (TAS-156), for callers who may
// read both analytics and traces. They connect a trace, which shows a
// pseudonym, to a session, which shows a name; nothing here adds either.

// maxTraceLinks is the most calls of a span in one answer, and the sessions on a
// page when the caller does not say.
const maxTraceLinks = maxCodingSessionPage

// CodingSessionTrace is an agent trace session with calls of a coding session.
type CodingSessionTrace struct {
	TraceSessionID string    `json:"trace_session_id"`
	AppID          uint      `json:"app_id"`
	StartedAt      time.Time `json:"started_at"`
	// Calls is how many of the coding session's calls are in it.
	Calls       int64  `json:"calls"`
	FirstSpanID string `json:"first_span_id"`
}

// CodingSessionTraceList is the traces of a coding session.
type CodingSessionTraceList struct {
	Data []CodingSessionTrace  `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
	// MissingReason is only there when the session has no traces.
	MissingReason agenttracing.TraceMissingReason `json:"missing_reason,omitempty" swaggertype:"string" enums:"tracing_off,not_traced,expired,unavailable"`
}

// AgentTraceCodingSession is a coding session with calls in a trace session.
type AgentTraceCodingSession struct {
	ID        uint      `json:"id"` // as in /analytics/coding-sessions
	ParentID  *uint     `json:"parent_id"`
	AppID     uint      `json:"app_id"`
	AgentType string    `json:"agent_type"`
	StartedAt time.Time `json:"started_at"`
	// Calls is how many of the session's own calls are in the trace.
	Calls       int64 `json:"calls"`
	FirstCallID uint  `json:"first_call_id"`
}

// AgentTraceCodingSessionList is the coding sessions of a trace session.
type AgentTraceCodingSessionList struct {
	Data []AgentTraceCodingSession `json:"data"`
	Meta CodingSessionPageMeta     `json:"meta"`
}

// AgentSpanCall is a usage record of one model call of a trace.
type AgentSpanCall struct {
	ID uint `json:"id"` // as in /analytics/coding-sessions/{id}/calls
	// CodingSessionID is the session that made the call, null for none.
	CodingSessionID *uint     `json:"coding_session_id"`
	Time            time.Time `json:"time"`
	LLMID           uint      `json:"llm_id"`
	Model           string    `json:"model"`
	Vendor          string    `json:"vendor"`
	// Last is set on the latest one.
	Last bool `json:"last"`
}

// AgentSpanCallList is the usage records of a span.
type AgentSpanCallList struct {
	Data []AgentSpanCall `json:"data"`
	// TotalCount can be more than Data has. The list has no pages, so it has no
	// meta either.
	TotalCount int64 `json:"total_count"`
}

func (a *API) traceLinks() agenttracing.Links {
	return agenttracing.Links{DB: a.service.DB, Service: a.agentTracing(), Retention: a.service.AgentTraceRetention}
}

// mayAlsoRead refuses a caller who may not read p, the permission for a link
// that its route does not check.
func mayAlsoRead(c *gin.Context, p authz.Permission) bool {
	if !authz.Can(c, p) {
		c.JSON(http.StatusForbidden, authz.Denied(p))
		return false
	}
	return true
}

// addCallTraces adds the trace of each call, or why it has none, when the
// caller may read traces and tracing is on. The list does not depend on it: if
// the traces cannot be read, their reason is TraceUnavailable.
func (a *API) addCallTraces(c *gin.Context, calls []CodingSessionCall) {
	if !authz.Can(c, authz.Read("traces")) {
		return
	}
	times := make(map[uint]time.Time, len(calls))
	for _, r := range calls {
		times[r.ID] = r.Time
	}
	traces, err := a.traceLinks().CallTraces(c.Request.Context(), agentTracingViewer(c), times)
	if errors.Is(err, agenttracing.ErrEnterpriseFeature) || errors.Is(err, agenttracing.ErrDisabled) {
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("the traces of a coding session's calls could not be read")
	}
	for i := range calls {
		r := &calls[i]
		tr, ok := traces[r.ID]
		if !ok {
			tr.Missing = agenttracing.TraceUnavailable
		}
		r.TraceSessionID, r.TraceSpanID, r.TraceMissingReason = tr.SessionID, tr.SpanID, tr.Missing
	}
}

// @Summary List the agent traces of a coding-agent session (Enterprise)
// @Description The agent trace sessions with calls of the session or of the sessions it started, newest first. missing_reason says why there are none: tracing_off (now), not_traced, expired, or unavailable when that is not known. Needs permission to read traces as well as analytics.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Traces per page (default and at most 100)"
// @Success 200 {object} CodingSessionTraceList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id}/traces [get]
// @Security BearerAuth
func (a *API) listCodingSessionTraces(c *gin.Context) {
	if !mayAlsoRead(c, authz.Read("traces")) {
		return
	}
	page, size, ok := codingSessionPageOf(c, maxTraceLinks)
	if !ok {
		return
	}
	unit, ok := a.codingSessionUnit(c)
	if !ok {
		return
	}
	rows, total, missing, err := a.traceLinks().SessionTraces(c.Request.Context(), agentTracingViewer(c), unit.ID, (page-1)*size, size)
	out := CodingSessionTraceList{Data: make([]CodingSessionTrace, len(rows)), MissingReason: missing,
		Meta: CodingSessionPageMeta{TotalCount: total, Page: page, PageSize: size}}
	for i, r := range rows {
		out.Data[i] = CodingSessionTrace{TraceSessionID: r.SessionID, AppID: r.AppID, StartedAt: r.StartedAt,
			Calls: r.Calls, FirstSpanID: hex.EncodeToString(r.FirstSpanID)}
	}
	respondAgentTracing(c, out, err)
}

// listAgentTraceCodingSessions godoc
// @Summary List the coding sessions of an agent session (Enterprise)
// @Description The coding-agent sessions that made the session's model calls, newest first. A session that another one started is listed too, with its parent_id. Needs permission to read analytics as well as traces.
// @Tags agent-tracing
// @Produce json
// @Param session_id path string true "Session id (UUID)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Sessions per page (default and at most 100)"
// @Success 200 {object} AgentTraceCodingSessionList
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /agent-tracing/sessions/{session_id}/coding-sessions [get]
func (a *API) listAgentTraceCodingSessions(c *gin.Context) {
	if !mayAlsoRead(c, authz.Read("analytics")) {
		return
	}
	id, ok := sessionIDParam(c)
	if !ok {
		return
	}
	page, size, ok := codingSessionPageOf(c, maxTraceLinks)
	if !ok {
		return
	}
	rows, total, err := a.traceLinks().CodingSessions(c.Request.Context(), agentTracingViewer(c), id, (page-1)*size, size)
	out := AgentTraceCodingSessionList{Data: make([]AgentTraceCodingSession, len(rows)),
		Meta: CodingSessionPageMeta{TotalCount: total, Page: page, PageSize: size}}
	for i, r := range rows {
		out.Data[i] = AgentTraceCodingSession{ID: r.ID, ParentID: r.ParentID, AppID: r.AppID,
			AgentType: analytics.DeclaredAgentTypeID(r.AgentType), StartedAt: r.StartedAt, Calls: r.Calls, FirstCallID: r.FirstCallID}
	}
	respondAgentTracing(c, out, err)
}

// listAgentSpanCalls godoc
// @Summary List the usage records of an agent span (Enterprise)
// @Description The usage records of one model call, oldest first, with the coding-agent session that made each. Failover attempts share a span, so there can be several: last marks the latest. Only the latest 100 are listed; total_count is of all. Needs permission to read analytics as well as traces.
// @Tags agent-tracing
// @Produce json
// @Param span_id path string true "Span id (16 lowercase hex)"
// @Param app_id query int true "App the span belongs to (ids are unique per App)"
// @Success 200 {object} AgentSpanCallList
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /agent-tracing/spans/{span_id}/coding-calls [get]
func (a *API) listAgentSpanCalls(c *gin.Context) {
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
	rows, err := a.traceLinks().SpanCalls(c.Request.Context(), agentTracingViewer(c), appID, id, maxTraceLinks)
	out := AgentSpanCallList{Data: make([]AgentSpanCall, len(rows))}
	for i, r := range rows {
		out.TotalCount = r.Total
		out.Data[i] = AgentSpanCall{ID: r.ID, CodingSessionID: r.WorkUnitID, Time: r.TimeStamp, LLMID: r.LLMID,
			Model: r.Name, Vendor: r.Vendor, Last: i == len(rows)-1}
	}
	respondAgentTracing(c, out, err)
}
