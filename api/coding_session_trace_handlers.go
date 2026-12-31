package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Links between coding sessions and agent traces (TAS-156), for callers who may
// read both analytics and traces. They connect a trace, which shows a
// pseudonym, to a session, which shows a name; nothing here adds either.

// maxTraceLinks is the most calls of a span in one answer, and the sessions on a
// page when the caller does not say.
const maxTraceLinks = maxCodingSessionPage

// TraceMissingReason says why a call or session has no link to a trace.
type TraceMissingReason string

const (
	TraceOff         TraceMissingReason = "tracing_off" // now, whatever it was then
	TraceNotTraced   TraceMissingReason = "not_traced"
	TraceExpired     TraceMissingReason = "expired"     // older than traces are kept
	TraceUnavailable TraceMissingReason = "unavailable" // not known, or not there yet
)

// CodingSessionTrace is an agent trace session with calls of a coding session.
type CodingSessionTrace struct {
	SessionID string    `json:"session_id"` // of agent tracing
	AppID     uint      `json:"app_id"`
	StartedAt time.Time `json:"started_at"`
	// Calls is how many of the coding session's calls are in it.
	Calls       int64  `json:"calls"`
	FirstSpanID string `json:"first_span_id"`
}

// CodingSessionTraceList is the traces of a coding session.
type CodingSessionTraceList struct {
	Data []CodingSessionTrace `json:"data"`
	// TotalCount is of all pages.
	TotalCount int64 `json:"total_count"`
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
	// MissingReason is only there when the session has no traces.
	MissingReason TraceMissingReason `json:"missing_reason,omitempty" swaggertype:"string" enums:"tracing_off,not_traced,expired,unavailable"`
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
	// TotalCount is of all pages.
	TotalCount int64 `json:"total_count"`
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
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
	// TotalCount can be more than Data has.
	TotalCount int64 `json:"total_count"`
}

// traceScope is the Apps whose traces the caller may see.
func traceScope(c *gin.Context) models.AgentTraceAppScope {
	v := agentTracingViewer(c)
	return models.AgentTraceAppScope{AllApps: v.AllApps, AppIDs: v.AppIDs}
}

// mayFollowTraceLinks refuses a caller who may not read p, the permission the
// route does not check, and answers as agent tracing does in Community Edition.
func (a *API) mayFollowTraceLinks(c *gin.Context, p authz.Permission) bool {
	if !authz.Can(c, p) {
		c.JSON(http.StatusForbidden, authz.Denied(p))
		return false
	}
	if !a.agentTracing().IsEnterpriseAvailable() {
		respondAgentTracing(c, nil, agenttracing.ErrEnterpriseFeature)
		return false
	}
	return true
}

// traceExpired reports whether traces of calls at that time are no longer kept.
func (a *API) traceExpired(at time.Time) bool {
	kept := a.service.AgentTraceRetention
	return kept > 0 && at.Before(time.Now().Add(-kept))
}

// addCallTraces adds the trace of each call, or why it has none, when the
// caller may read traces and tracing is on. The list does not depend on it: if
// the traces cannot be read, their reason is TraceUnavailable.
func (a *API) addCallTraces(c *gin.Context, calls []CodingSessionCall) {
	if !a.agentTracing().Running() || !authz.Can(c, authz.Read("traces")) {
		return
	}
	ids := make([]uint, len(calls))
	for i, r := range calls {
		ids[i] = r.ID
	}
	traces, err := models.CallTraces(a.service.DB.WithContext(c.Request.Context()), traceScope(c), ids)
	if err != nil {
		log.Error().Err(err).Msg("the traces of a coding session's calls could not be read")
		for i := range calls {
			calls[i].TraceMissingReason = TraceUnavailable
		}
		return
	}
	for i := range calls {
		r := &calls[i]
		switch tr := traces[r.ID]; {
		case tr.SpanID != "":
			r.TraceSessionID, r.TraceSpanID = tr.SessionID, tr.SpanID
		case tr.Untraced:
			r.TraceMissingReason = TraceNotTraced
		case a.traceExpired(r.Time):
			r.TraceMissingReason = TraceExpired
		default:
			r.TraceMissingReason = TraceUnavailable
		}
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
	if !a.mayFollowTraceLinks(c, authz.Read("traces")) {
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
	out := CodingSessionTraceList{Data: []CodingSessionTrace{}, Page: page, PageSize: size}
	if !a.agentTracing().Running() {
		out.MissingReason = TraceOff
		c.JSON(http.StatusOK, out)
		return
	}
	db := a.service.DB.WithContext(c.Request.Context())
	rows, total, err := models.SessionTraces(db, traceScope(c), unit.ID, (page-1)*size, size)
	if err == nil && total == 0 {
		out.MissingReason, err = a.sessionTraceMissing(db, unit.ID)
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to list the session's traces")
		return
	}
	out.TotalCount = total
	for _, r := range rows {
		out.Data = append(out.Data, CodingSessionTrace{SessionID: r.SessionID, AppID: r.AppID, StartedAt: r.StartedAt,
			Calls: r.Calls, FirstSpanID: hex.EncodeToString(r.FirstSpanID)})
	}
	c.JSON(http.StatusOK, out)
}

// sessionTraceMissing is the reason all calls of the session share, else
// TraceUnavailable.
func (a *API) sessionTraceMissing(db *gorm.DB, workUnitID uint) (TraceMissingReason, error) {
	f, err := models.GetSessionTraceFacts(db, workUnitID)
	switch {
	case err != nil:
		return "", err
	case f.Calls > 0 && f.Untraced == f.Calls:
		return TraceNotTraced, nil
	case f.Calls > 0 && f.Untraced == 0 && a.traceExpired(f.LastCallAt):
		return TraceExpired, nil
	}
	return TraceUnavailable, nil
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
	if !a.mayFollowTraceLinks(c, authz.Read("analytics")) {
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
	if !a.agentTracing().Running() {
		respondAgentTracing(c, nil, agenttracing.ErrDisabled)
		return
	}
	db, scope := a.service.DB.WithContext(c.Request.Context()), traceScope(c)
	sess, err := models.GetAgentTraceSession(db, scope, id)
	if err != nil {
		respondAgentTracing(c, nil, traceNotFound(err))
		return
	}
	rows, total, err := models.TraceCodingSessions(db, scope, sess.AppID, sess.ID, (page-1)*size, size)
	out := AgentTraceCodingSessionList{Data: []AgentTraceCodingSession{}, TotalCount: total, Page: page, PageSize: size}
	for _, r := range rows {
		out.Data = append(out.Data, AgentTraceCodingSession{ID: r.ID, ParentID: r.ParentID, AppID: r.AppID,
			AgentType: analytics.DeclaredAgentTypeID(r.AgentType), StartedAt: r.StartedAt, Calls: r.Calls, FirstCallID: r.FirstCallID})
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
	if !a.mayFollowTraceLinks(c, authz.Read("analytics")) {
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
	if !a.agentTracing().Running() {
		respondAgentTracing(c, nil, agenttracing.ErrDisabled)
		return
	}
	db, scope := a.service.DB.WithContext(c.Request.Context()), traceScope(c)
	if _, err := models.GetAgentTraceSpan(db, scope, appID, id); err != nil {
		respondAgentTracing(c, nil, traceNotFound(err))
		return
	}
	rows, err := models.SpanCalls(db, scope, appID, id, maxTraceLinks)
	out := AgentSpanCallList{Data: make([]AgentSpanCall, len(rows))}
	for i, r := range rows {
		out.TotalCount = r.Total
		out.Data[i] = AgentSpanCall{ID: r.ID, CodingSessionID: r.WorkUnitID, Time: r.TimeStamp, LLMID: r.LLMID,
			Model: r.Name, Vendor: r.Vendor, Last: i == len(rows)-1}
	}
	respondAgentTracing(c, out, err)
}

func traceNotFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return agenttracing.ErrNotFound
	}
	return err
}
