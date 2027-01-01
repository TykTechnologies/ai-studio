package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Sessions of coding agents (TAS-83), from what their calls said about
// themselves. Both editions have them; agent call tracing is not needed.

// maxCodingSessionPage is the most sessions or calls in one page.
const maxCodingSessionPage = 100

// recordedCostScale is the unit of a recorded cost: the currency's amount
// times this.
const recordedCostScale = 10000

// CodingSessionUsage is a session's usage in one currency.
type CodingSessionUsage struct {
	Currency         string `json:"currency"`
	Calls            int64  `json:"calls"`
	PromptTokens     int64  `json:"prompt_tokens"`
	ResponseTokens   int64  `json:"response_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
	// ReasoningTokens is part of ResponseTokens, for the calls whose vendor
	// reported it.
	ReasoningTokens int64   `json:"reasoning_tokens"`
	Cost            float64 `json:"cost"`
}

// CodingSession is one session.
type CodingSession struct {
	ID uint `json:"id"`
	// SessionID is the id the client sent, which can be any text. Only with
	// permission to read the proxy logs, which show it too.
	SessionID string `json:"session_id,omitempty"`
	// AgentType is the id the catalog lists the agent type under, "" when it
	// is not known: any client can name a session.
	AgentType        string `json:"agent_type"`
	AgentTypeVersion string `json:"agent_type_version"`
	AppID            uint   `json:"app_id"`
	AppName          string `json:"app_name"`
	// UserID is null when no Studio user is known. Such a session is not one
	// person's: callers of an App who send the same session id share it.
	UserID      *uint  `json:"user_id"`
	UserName    string `json:"user_name"`
	ProjectID   *uint  `json:"project_id"`
	ProjectName string `json:"project_name"`
	// ParentID is the session that started this one, as a sub-agent.
	ParentID *uint `json:"parent_id"`
	// StartedAt and LastCallAt are the first and the latest call. Nothing says
	// that a session is over. LastCallAt is null for a session known only as
	// another one's parent.
	StartedAt  time.Time  `json:"started_at"`
	LastCallAt *time.Time `json:"last_call_at"`
	// Turns is how many user prompts the session's own calls name, null when
	// the harness names none.
	Turns *int64 `json:"turns"`
	// Usage has one entry per currency. It includes the sessions this one
	// started, which are listed too: do not add up the list.
	Usage []CodingSessionUsage `json:"usage"`
}

// CodingSessionPageMeta is where a page is in its list.
type CodingSessionPageMeta struct {
	TotalCount int64 `json:"total_count"`
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
}

// CodingSessionList is a page of sessions.
type CodingSessionList struct {
	Data []CodingSession       `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
}

// maxSessionGovernanceNames is the most policies, and repositories, of a session
// that are listed: clients name them.
const maxSessionGovernanceNames = 5

// CodingSessionPolicy is a managed policy that calls of a session named.
type CodingSessionPolicy struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	// Verification is "verified" when a token issued by the gateway named the
	// policy; with any other value it is the client's word.
	Verification string `json:"verification"`
	Calls        int64  `json:"calls"`
}

// CodingSessionGovernance is the rules a session ran under, from what its calls
// recorded. Except for AgentTypeSources it includes the sessions it started.
type CodingSessionGovernance struct {
	// AgentTypeSources is how the agent type of its own calls was established:
	// registry, token, declared or detected. Only the first two are verified.
	AgentTypeSources []string `json:"agent_type_sources"`
	// VersionFlags has below_min or blocked when a call's agent version was not
	// accepted by the catalog.
	VersionFlags []models.AgentVersionFlag `json:"version_flags" swaggertype:"array,string"`
	// AgentTypeMismatches has unexpected or unknown when the project expects
	// other agent types than a call's.
	AgentTypeMismatches []models.AgentTypeMismatch `json:"agent_type_mismatches" swaggertype:"array,string"`
	// Policies are at most 5, most used first; MorePolicies says there are others.
	Policies           []CodingSessionPolicy `json:"policies"`
	MorePolicies       bool                  `json:"more_policies"`
	CallsWithoutPolicy int64                 `json:"calls_without_policy"`
	// Repositories are the addresses the client gave, without credentials: at
	// most 5, last used first. MoreRepositories says there are others.
	Repositories     []string `json:"repositories"`
	MoreRepositories bool     `json:"more_repositories"`
	// SessionCap is the spend cap set now for such a session (Enterprise). It is
	// not there when there is none, for a session without a known user, which is
	// not capped, and when SessionCapNeeds has something. What was used of it is
	// the session's usage; Microgateways enforce it by their own count, which can
	// be lower. autonomy_class says that it is the cap for autonomous sessions: it
	// can only be there if the latest call that says how the agent runs says so.
	// Microgateways also refuse a session once one above it has spent its own cap;
	// that is not shown here.
	SessionCap *SessionCap `json:"session_cap,omitempty"`
	// SessionCapNeeds is the permissions the caller lacks to see whether the
	// session has a cap: projects:read for a session in a project, unless they
	// hold it in the project's Workspace or are a Lead or Coordinator of the
	// project, and agent-types:read for one with an agent type. It says nothing about whether
	// there is a cap.
	SessionCapNeeds []string `json:"session_cap_needs,omitempty"`
}

// CodingSessionDetail is one session with the rules it ran under.
type CodingSessionDetail struct {
	CodingSession
	// UsageGaps is about Usage.
	UsageGaps
	Governance CodingSessionGovernance `json:"governance"`
}

// CodingSessionResponse is one session.
type CodingSessionResponse struct {
	Data CodingSessionDetail `json:"data"`
}

// CodingSessionCall is one call of a session, without its content.
type CodingSessionCall struct {
	ID uint `json:"id"`
	// CodingSessionID is the session that made the call: the one asked for, or
	// one it started.
	CodingSessionID  uint                    `json:"coding_session_id"`
	Time             time.Time               `json:"time"`
	LLMID            uint                    `json:"llm_id"`
	Model            string                  `json:"model"`
	Vendor           string                  `json:"vendor"`
	TurnID           string                  `json:"turn_id"`
	RequestClass     models.RequestClass     `json:"request_class" swaggertype:"string"`
	AgentType        string                  `json:"agent_type"` // as the call gave it
	AgentTypeVersion string                  `json:"agent_type_version"`
	AgentTypeSource  string                  `json:"agent_type_source"`
	AgentVersionFlag models.AgentVersionFlag `json:"agent_version_flag" swaggertype:"string"`
	// AgentTypeMismatch is "unexpected" or "unknown" for a call whose project
	// expects other agent types, else "". AgentTypeSource says how sure the
	// agent type is.
	AgentTypeMismatch models.AgentTypeMismatch `json:"agent_type_mismatch" swaggertype:"string"`
	PromptTokens      int                      `json:"prompt_tokens"`
	ResponseTokens    int                      `json:"response_tokens"`
	CacheWriteTokens  int                      `json:"cache_write_tokens"`
	CacheReadTokens   int                      `json:"cache_read_tokens"`
	TotalTokens       int                      `json:"total_tokens"`
	ReasoningTokens   *int                     `json:"reasoning_tokens"`
	ToolCalls         int                      `json:"tool_calls"`
	Cost              float64                  `json:"cost"`
	Currency          string                   `json:"currency"`
	DurationMS        *int                     `json:"duration_ms"` // null when not measured
	// RequestID finds the call in the proxy logs. Only with permission to read
	// those.
	RequestID string `json:"request_id,omitempty"`
	// TraceSessionID and TraceSpanID are the call's step in agent tracing, or
	// TraceMissingReason says why there is none. Only while tracing is on, and
	// with permission to read traces.
	TraceSessionID     string                          `json:"trace_session_id,omitempty"`
	TraceSpanID        string                          `json:"trace_span_id,omitempty"`
	TraceMissingReason agenttracing.TraceMissingReason `json:"trace_missing_reason,omitempty" swaggertype:"string" enums:"not_traced,expired,unavailable"`
}

// CodingSessionCallList is a page of calls.
type CodingSessionCallList struct {
	Data []CodingSessionCall   `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
}

// @Summary List coding-agent sessions
// @Description Sessions of coding agents whose first call was in the period, latest first, with their usage. The usage of a session includes the sessions it started, which are listed too, so the list must not be added up. A session without a known Studio user has user_id null and is not one person's. Every client that sends a session id has sessions here; agent_type is empty for one that is not a known coding agent. session_id is only there with permission to read the proxy logs.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param agent_type_id query string false "Only this agent type of the catalog"
// @Param app_id query int false "Only this App"
// @Param user_id query int false "Only this Studio user; 0 for sessions without a known user"
// @Param project_id query int false "Only this project"
// @Param session_id query string false "Only the sessions with this id, as the client sent it; needs permission to read the proxy logs"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Sessions per page (default 25, at most 100)"
// @Success 200 {object} CodingSessionList
// @Failure 400 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions [get]
// @Security BearerAuth
func (a *API) listCodingSessions(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	var f analytics.CodingSessionFilter
	var ok bool
	if f.AgentType, ok = agentTypeQuery(c); !ok {
		return
	}
	if f.AppID, ok = optionalUintQuery(c, "app_id"); !ok {
		return
	}
	if f.UserID, ok = optionalUintQuery(c, "user_id"); !ok {
		return
	}
	if f.ProjectID, ok = optionalUintQuery(c, "project_id"); !ok {
		return
	}
	if v := c.Query("session_id"); v != "" {
		if logs := authz.Read("proxy-logs"); !authz.Can(c, logs) {
			c.JSON(http.StatusForbidden, authz.Denied(logs))
			return
		}
		f.SessionID = &v
	}
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	units, total, err := analytics.CodingSessions(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, f, (page-1)*size, size)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to list the sessions")
		return
	}
	sessions, err := a.codingSessions(c, units)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the sessions' usage")
		return
	}
	c.JSON(http.StatusOK, CodingSessionList{Data: sessions, Meta: CodingSessionPageMeta{TotalCount: total, Page: page, PageSize: size}})
}

// @Summary Get a coding-agent session
// @Description One session with its usage, which includes the sessions it started, and the rules it ran under (governance). incomplete says that calls that could belong to it are deleted by now. session_id is only there with permission to read the proxy logs, and governance.session_cap only with permission to read the settings it can come from; governance.session_cap_needs names what is missing.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Success 200 {object} CodingSessionResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id} [get]
// @Security BearerAuth
func (a *API) getCodingSession(c *gin.Context) {
	unit, ok := a.codingSessionUnit(c)
	if !ok {
		return
	}
	sessions, err := a.codingSessions(c, []models.WorkUnit{*unit})
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the session's usage")
		return
	}
	governance, err := a.codingSessionGovernance(c, unit)
	if c.IsAborted() {
		return // answered
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the rules the session ran under")
		return
	}
	gaps, err := sessionUsageGaps(a.service.DB.WithContext(c.Request.Context()), []uint{unit.ID})
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to read which calls are deleted")
		return
	}
	c.JSON(http.StatusOK, CodingSessionResponse{Data: CodingSessionDetail{CodingSession: sessions[0], UsageGaps: gaps, Governance: governance}})
}

func (a *API) codingSessionGovernance(c *gin.Context, unit *models.WorkUnit) (CodingSessionGovernance, error) {
	db := a.service.DB.WithContext(c.Request.Context())
	g, err := models.SessionGovernanceOf(db, unit.ID, maxSessionGovernanceNames)
	if err != nil {
		return CodingSessionGovernance{}, err
	}
	out := CodingSessionGovernance{
		AgentTypeSources: append([]string{}, g.AgentTypeSources...), VersionFlags: append([]models.AgentVersionFlag{}, g.VersionFlags...),
		AgentTypeMismatches: append([]models.AgentTypeMismatch{}, g.TypeMismatches...),
		Policies:            make([]CodingSessionPolicy, len(g.Policies)), MorePolicies: g.MorePolicies, CallsWithoutPolicy: g.CallsWithoutPolicy,
		Repositories: append([]string{}, g.Repositories...), MoreRepositories: g.MoreRepositories,
	}
	for i, p := range g.Policies {
		out.Policies[i] = CodingSessionPolicy(p)
	}
	if !budget.IsEnterpriseAvailable() || unit.UserID == 0 {
		return out, nil // never capped
	}
	var project *models.Project // nil too for one that is deleted, and its cap with it
	if unit.ProjectID != nil {
		var found []models.Project
		if err := db.Where("id = ?", *unit.ProjectID).Limit(1).Find(&found).Error; err != nil {
			return out, err
		}
		if len(found) > 0 {
			project = &found[0]
		}
	}
	out.SessionCapNeeds = a.sessionCapNeeds(c, project, unit.AgentType)
	if len(out.SessionCapNeeds) > 0 || c.IsAborted() {
		return out, nil
	}
	var projectID uint
	if project != nil {
		projectID = project.ID
	}
	if projectID == 0 && unit.AgentType == "" {
		return out, nil // nothing a cap could be set for
	}
	autonomy, err := models.SessionAutonomy(db, unit.ID)
	if err != nil {
		return out, err
	}
	limit, err := a.service.SessionCapFor(c.Request.Context(), budget.Session{ProjectID: projectID, AgentType: unit.AgentType, Autonomy: string(autonomy)})
	if limit != nil {
		sessionCap := newSessionCap(limit.Amount, limit.AutonomyClass, limit.BudgetExhaustion)
		out.SessionCap = &sessionCap
	}
	return out, err
}

// sessionCapNeeds returns what the caller lacks to read every setting that the
// cap of a session in the project (nil for none) and of the agent type can come
// from, by the rules of the routes that read them. It does not depend on which of
// them has a cap: showing only one could show the higher one, or tell that there
// is another.
func (a *API) sessionCapNeeds(c *gin.Context, project *models.Project, agentType string) (missing []string) {
	if project != nil {
		p := authz.Read("projects")
		if _, ok := a.mayOnProject(c, project, p, projectSessionCapsRole); !ok {
			missing = append(missing, p.String())
		}
	}
	// Agent types are in no Workspace.
	if p := authz.Read("agent-types"); agentType != "" && !authz.Can(c, p) {
		missing = append(missing, p.String())
	}
	return missing
}

// @Summary List the calls of a coding-agent session
// @Description The calls of the session and of the sessions it started, oldest first, without their content. request_id, which finds a call in the proxy logs, is only there with permission to read those. With permission to read traces, and while agent tracing is on (Enterprise), each call also has trace_session_id and trace_span_id, or trace_missing_reason.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Calls per page (default 25, at most 100)"
// @Success 200 {object} CodingSessionCallList
// @Failure 400 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id}/calls [get]
// @Security BearerAuth
func (a *API) listCodingSessionCalls(c *gin.Context) {
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	unit, ok := a.codingSessionUnit(c)
	if !ok {
		return
	}
	calls, total, err := models.SessionCalls(a.service.DB.WithContext(c.Request.Context()), unit.ID, (page-1)*size, size)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to list the session's calls")
		return
	}
	logs := authz.Can(c, authz.Read("proxy-logs"))
	out := make([]CodingSessionCall, len(calls))
	for i, r := range calls {
		out[i] = CodingSessionCall{
			ID: r.ID, CodingSessionID: r.WorkUnitID, Time: r.TimeStamp, LLMID: r.LLMID, Model: r.Name, Vendor: r.Vendor,
			TurnID: r.TurnID, RequestClass: r.RequestClass,
			AgentType: r.AgentTypeID, AgentTypeVersion: r.AgentTypeVersion, AgentTypeSource: r.AgentTypeSource, AgentVersionFlag: r.AgentVersionFlag,
			AgentTypeMismatch: r.AgentTypeMismatch,
			PromptTokens:      r.PromptTokens, ResponseTokens: r.ResponseTokens,
			CacheWriteTokens: r.CacheWritePromptTokens, CacheReadTokens: r.CacheReadPromptTokens,
			TotalTokens: r.TotalTokens, ReasoningTokens: r.ReasoningTokens, ToolCalls: r.ToolCalls,
			Cost: r.Cost / recordedCostScale, Currency: r.Currency,
		}
		if r.TotalTimeMS > 0 {
			out[i].DurationMS = &calls[i].TotalTimeMS
		}
		if logs {
			out[i].RequestID = r.RequestID
		}
	}
	a.addCallTraces(c, out)
	c.JSON(http.StatusOK, CodingSessionCallList{Data: out, Meta: CodingSessionPageMeta{TotalCount: total, Page: page, PageSize: size}})
}

// codingSessionPage reads page and page_size.
func codingSessionPage(c *gin.Context) (page, size int, ok bool) {
	return codingSessionPageOf(c, 25)
}

// codingSessionPageOf is codingSessionPage with another default size.
func codingSessionPageOf(c *gin.Context, defaultSize int) (page, size int, ok bool) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 1_000_000 {
		analyticsBadRequest(c, "Invalid page")
		return 0, 0, false
	}
	size, err = strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(defaultSize)))
	if err != nil || size < 1 || size > maxCodingSessionPage {
		analyticsBadRequest(c, "page_size must be 1 to 100")
		return 0, 0, false
	}
	return page, size, true
}

// codingSessionUnit is the session the path names.
func (a *API) codingSessionUnit(c *gin.Context) (*models.WorkUnit, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		analyticsBadRequest(c, "Invalid session ID")
		return nil, false
	}
	var unit models.WorkUnit
	err = a.service.DB.WithContext(c.Request.Context()).Where("id = ? AND type = ?", id, models.WorkUnitSession).First(&unit).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "Session not found")
		return nil, false
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the session")
		return nil, false
	}
	return &unit, true
}

func codingSessionUsage(r models.SessionUsage) CodingSessionUsage {
	return CodingSessionUsage{
		Currency: r.Currency, Calls: r.Calls, PromptTokens: r.PromptTokens, ResponseTokens: r.ResponseTokens,
		CacheWriteTokens: r.CacheWriteTokens, CacheReadTokens: r.CacheReadTokens, TotalTokens: r.TotalTokens,
		ReasoningTokens: r.ReasoningTokens, Cost: r.Cost / recordedCostScale,
	}
}

// codingSessions adds names, turns and usage to units.
func (a *API) codingSessions(c *gin.Context, units []models.WorkUnit) ([]CodingSession, error) {
	db := a.service.DB.WithContext(c.Request.Context())
	var ids, apps, users, projects []uint
	for _, u := range units {
		ids, apps = append(ids, u.ID), append(apps, u.AppID)
		if u.UserID != 0 {
			users = append(users, u.UserID)
		}
		if u.ProjectID != nil {
			projects = append(projects, *u.ProjectID)
		}
	}
	appNames, err := models.AgentTraceNames(db, "app", apps)
	if err != nil {
		return nil, err
	}
	userNames, err := models.AgentTraceNames(db, "user", users)
	if err != nil {
		return nil, err
	}
	projectNames, err := models.AgentTraceNames(db, "project", projects)
	if err != nil {
		return nil, err
	}
	turns, err := models.SessionTurns(db, ids)
	if err != nil {
		return nil, err
	}
	rows, err := models.SessionUsages(db, ids)
	if err != nil {
		return nil, err
	}
	usage := map[uint][]CodingSessionUsage{}
	for _, r := range rows {
		usage[r.WorkUnitID] = append(usage[r.WorkUnitID], codingSessionUsage(r))
	}
	logs := authz.Can(c, authz.Read("proxy-logs"))
	out := make([]CodingSession, len(units))
	for i, u := range units {
		s := CodingSession{
			ID: u.ID, AgentType: analytics.DeclaredAgentTypeID(u.AgentType), AgentTypeVersion: u.AgentTypeVersion,
			AppID: u.AppID, AppName: appNames[u.AppID], ProjectID: u.ProjectID, ParentID: u.ParentID,
			StartedAt: u.StartedAt, LastCallAt: u.EndedAt, Usage: usage[u.ID],
		}
		if logs {
			s.SessionID = u.ExternalKey
		}
		if u.UserID != 0 {
			s.UserID, s.UserName = &units[i].UserID, userNames[u.UserID]
		}
		if u.ProjectID != nil {
			s.ProjectName = projectNames[*u.ProjectID]
		}
		if n, ok := turns[u.ID]; ok {
			s.Turns = &n
		}
		if s.Usage == nil {
			s.Usage = []CodingSessionUsage{}
		}
		out[i] = s
	}
	return out, nil
}
