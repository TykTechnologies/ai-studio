package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/agentintegrity"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The integrity of the tools and instruction files of coding agents (TAS-111):
// what changed, and what administrators approve.

const maxIntegrityPage = 100

// IntegrityUser is a Studio user. Name and Email are only for readers who may see
// users.
type IntegrityUser struct {
	ID    uint   `json:"id"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// IntegrityWatch says whether changes of a tool open alerts.
type IntegrityWatch struct {
	Watched bool `json:"watched"`
	// ChangedBy and ChangedAt are null when no administrator said so.
	ChangedBy *IntegrityUser `json:"changed_by"`
	ChangedAt *time.Time     `json:"changed_at"`
}

// IntegritySubject is the tool or instruction file that something is about.
type IntegritySubject struct {
	Kind      models.IntegrityKind `json:"kind"`
	Namespace string               `json:"namespace"`
	// Server is the tool's MCP server, empty for a tool of the agent itself and
	// for a file. Name is empty for the description of a server as a whole. Both
	// are as the client sent them, for filters.
	Server string `json:"server"`
	Name   string `json:"name"`
	// DisplayServer and DisplayName are the same to show: what would hide or
	// reorder text is replaced.
	DisplayServer string `json:"display_server"`
	DisplayName   string `json:"display_name"`
	WireFormat    string `json:"wire_format,omitempty"`
	// Watch is null for a file.
	Watch *IntegrityWatch `json:"watch"`
}

// IntegrityAlertResponse is an alert about a new, changed or suspicious version.
type IntegrityAlertResponse struct {
	ID uint `json:"id"`
	IntegritySubject
	VersionID uint `json:"version_id"`
	// PreviousVersionID is the approved version it differs from, null if none.
	PreviousVersionID *uint `json:"previous_version_id"`
	// Status is open or approved, and VersionStatus pending or approved.
	Status        string                 `json:"status"`
	VersionStatus models.IntegrityStatus `json:"version_status"`
	Flags         []string               `json:"flags"`
	// AgentTypes are those of the sessions, as clients name themselves.
	AgentTypes []string `json:"agent_types"`
	// Sessions is how many saw the version, up to a limit. With MoreSessions there
	// were more than that.
	Sessions     int64          `json:"sessions"`
	MoreSessions bool           `json:"more_sessions"`
	FirstSeenAt  time.Time      `json:"first_seen_at"`
	OpenedAt     time.Time      `json:"opened_at"`
	LastSeenAt   time.Time      `json:"last_seen_at"`
	ClosedBy     *IntegrityUser `json:"closed_by"`
	ClosedAt     *time.Time     `json:"closed_at"`
}

// IntegrityVersionResponse is a version of a tool definition or instruction file.
type IntegrityVersionResponse struct {
	ID uint `json:"id"`
	IntegritySubject
	AgentType string `json:"agent_type,omitempty"`
	// Confidence is how sure it is that a text was the file, and not pasted.
	Confidence  string                 `json:"confidence,omitempty"`
	Status      models.IntegrityStatus `json:"status"`
	Flags       []string               `json:"flags"`
	FirstSeenAt time.Time              `json:"first_seen_at"`
	LastSeenAt  time.Time              `json:"last_seen_at"`
	ApprovedBy  *IntegrityUser         `json:"approved_by"`
	ApprovedAt  *time.Time             `json:"approved_at"`
	// OtherAgentTypes have another definition of the same tool approved.
	OtherAgentTypes []string `json:"other_agent_types,omitempty"`
}

// IntegritySessionResponse is a session that saw a version.
type IntegritySessionResponse struct {
	AppID     uint           `json:"app_id"`
	User      *IntegrityUser `json:"user"` // null for none
	SessionID string         `json:"session_id"`
	AgentType string         `json:"agent_type"`
	SeenAt    time.Time      `json:"seen_at"`
	// HidingPath: the path of the instruction file hides something.
	HidingPath bool   `json:"hiding_path"`
	Confidence string `json:"confidence,omitempty"`
	// CodingSessionID is the coding session, for readers of analytics, and
	// AgentSessionID the traced session, for readers of traces.
	CodingSessionID *uint  `json:"coding_session_id,omitempty"`
	AgentSessionID  string `json:"agent_session_id,omitempty"`
	// AgentSpanID is the trace step of the call recorded for the session, and
	// TraceMissingReason says why there is none. All three are for readers of
	// traces, while agent tracing is on.
	AgentSpanID        string                          `json:"agent_span_id,omitempty"`
	TraceMissingReason agenttracing.TraceMissingReason `json:"trace_missing_reason,omitempty" swaggertype:"string" enums:"not_traced,expired,unavailable"`
}

// IntegrityLimitResponse is the alert that an App has too many changes.
type IntegrityLimitResponse struct {
	Kind      models.IntegrityKind `json:"kind"`
	Namespace string               `json:"namespace"`
	AppID     uint                 `json:"app_id"`
	Message   string               `json:"message"`
	Flags     []string             `json:"flags"`
	LeftOut   int64                `json:"left_out"`
	RaisedAt  *time.Time           `json:"raised_at"`
	LastAt    *time.Time           `json:"last_at"`
}

// IntegrityContentResponse are the texts of a version and the one it is compared
// with: the approved one of a tool, or an earlier one of an instruction file from the
// same session. Previous is null when there is none.
type IntegrityContentResponse struct {
	Current  agentintegrity.Content         `json:"current"`
	Previous *agentintegrity.EarlierContent `json:"previous"`
	// NoComparison is why an instruction file has no Previous: only_changed_lines,
	// no_earlier_text, redacted_or_cut or not_captured.
	NoComparison string `json:"no_comparison,omitempty"`
}

// IntegritySettingsResponse are the settings of integrity alerts.
type IntegritySettingsResponse struct {
	// RequireApprovedFiles opens an alert for every instruction file that nobody
	// approved.
	RequireApprovedFiles bool `json:"require_approved_files"`
	// LedgerEnabled: without the context ledger nothing is checked.
	LedgerEnabled bool `json:"ledger_enabled"`
}

// IntegrityListMeta is the page of a list.
type IntegrityListMeta struct {
	TotalCount int64 `json:"total_count"`
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
}

// requireIntegrity answers 402 in Community Edition. No answer is cached: they
// have names, sessions and content.
func requireIntegrity(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !config.IsEnterprise() {
		c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired("Integrity alerts need the Enterprise Edition"))
		return
	}
	c.Next()
}

func (a *API) integrityDB(c *gin.Context) *gorm.DB {
	return a.service.DB.WithContext(c.Request.Context())
}

func integrityError(c *gin.Context, err error) {
	var newFlags *models.NewIntegrityFlagsError
	switch {
	case errors.As(err, &newFlags):
		refused := IntegrityNewFlagsResponse{AlertID: newFlags.AlertID, Flags: newFlags.Flags}
		refused.Errors = append(refused.Errors, struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{"Conflict", "There is a new reason to look at this version. Look at it again before you approve it."})
		c.JSON(http.StatusConflict, refused)
	case errors.Is(err, gorm.ErrRecordNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", "not found")
	case errors.Is(err, agenttracing.ErrAuditUnavailable):
		jsonError(c, http.StatusServiceUnavailable, "Service Unavailable", err.Error())
	default:
		logger.Errorf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
}

// IntegrityApproval is what an administrator saw of a version on approving it.
type IntegrityApproval struct {
	Flags []string `json:"flags"`
}

// IntegrityNewFlagsResponse refuses an approval: the version, or its open alert,
// has flags that hide text and that the request lacks.
type IntegrityNewFlagsResponse struct {
	ErrorResponse
	AlertID uint     `json:"alert_id,omitempty"`
	Flags   []string `json:"flags"`
}

// approveIntegrity approves a version with the flags that the request says the
// administrator saw.
func (a *API) approveIntegrity(c *gin.Context, kind models.IntegrityKind, versionID uint) bool {
	var shown IntegrityApproval
	if err := c.ShouldBindJSON(&shown); err != nil && !errors.Is(err, io.EOF) {
		jsonError(c, http.StatusBadRequest, "Bad Request", "Invalid request body")
		return false
	}
	if _, err := models.ApproveIntegrityVersion(a.integrityDB(c), kind, versionID, shown.Flags, currentUserID(c), time.Now()); err != nil {
		integrityError(c, err)
		return false
	}
	return true
}

// integrityPage reads page and page_size.
func integrityPage(c *gin.Context) (m IntegrityListMeta, offset int, ok bool) {
	m = IntegrityListMeta{Page: 1, PageSize: 25}
	for name, p := range map[string]struct {
		v    *int
		most int
	}{"page": {&m.Page, 1_000_000}, "page_size": {&m.PageSize, maxIntegrityPage}} {
		v, given := c.GetQuery(name)
		if !given {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > p.most {
			jsonError(c, http.StatusBadRequest, "Bad Request", "Invalid "+name)
			return m, 0, false
		}
		*p.v = n
	}
	return m, (m.Page - 1) * m.PageSize, true
}

// oneOf reads a parameter that has to be one of values, or absent.
func oneOf(c *gin.Context, name string, values ...string) (string, bool) {
	v := c.Query(name)
	if v != "" && !slices.Contains(values, v) {
		jsonError(c, http.StatusBadRequest, "Bad Request", "Invalid "+name)
		return "", false
	}
	return v, true
}

// integrityUsers are the users of ids, with names if the reader may see them. A
// deleted user has the id only.
type integrityUsers map[uint]models.User

func (a *API) integrityUsers(c *gin.Context, ids []uint) (integrityUsers, error) {
	users := integrityUsers{}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 || !authz.Can(c, authz.Read("users")) {
		return users, nil
	}
	var found []models.User
	if err := a.integrityDB(c).Select("id", "name", "email").Where("id IN ?", ids).Find(&found).Error; err != nil {
		return nil, err
	}
	for _, u := range found {
		users[u.ID] = u
	}
	return users, nil
}

func (u integrityUsers) of(id uint) *IntegrityUser {
	if id == 0 {
		return nil
	}
	return &IntegrityUser{ID: id, Name: u[id].Name, Email: u[id].Email}
}

func integritySubject(kind models.IntegrityKind, namespace, server, name, format string, w *models.IntegrityToolWatch, users integrityUsers) IntegritySubject {
	s := IntegritySubject{Kind: kind, Namespace: namespace, Server: server, Name: name, WireFormat: format,
		DisplayServer: agentgovernance.DisplayName(server), DisplayName: agentgovernance.DisplayName(name)}
	if w != nil {
		watch := integrityWatch(*w, users)
		s.Watch = &watch
	}
	return s
}

func integrityWatch(w models.IntegrityToolWatch, users integrityUsers) IntegrityWatch {
	out := IntegrityWatch{Watched: w.Watched, ChangedBy: users.of(w.ChangedBy)}
	if !w.ChangedAt.IsZero() {
		out.ChangedAt = &w.ChangedAt
	}
	return out
}

func list[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func displayNames(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = agentgovernance.DisplayName(n)
	}
	return out
}

func (a *API) integrityAlertResponses(c *gin.Context, rows []models.IntegrityAlertView) ([]IntegrityAlertResponse, error) {
	var ids []uint
	for _, r := range rows {
		ids = append(ids, r.ClosedBy)
		if r.Watch != nil {
			ids = append(ids, r.Watch.ChangedBy)
		}
	}
	users, err := a.integrityUsers(c, ids)
	if err != nil {
		return nil, err
	}
	out := make([]IntegrityAlertResponse, len(rows))
	for i, r := range rows {
		out[i] = IntegrityAlertResponse{ID: r.ID, VersionID: r.VersionID, PreviousVersionID: r.PreviousVersionID,
			IntegritySubject: integritySubject(r.Kind, r.Namespace, r.Server, r.Name, r.WireFormat, r.Watch, users),
			Status:           r.Status, VersionStatus: r.VersionStatus, Flags: list(r.Flags), AgentTypes: displayNames(r.AgentTypes),
			Sessions: min(r.Sessions, models.IntegrityAlertSessions), MoreSessions: r.Sessions > models.IntegrityAlertSessions,
			FirstSeenAt: r.FirstSeenAt, OpenedAt: r.OpenedAt, LastSeenAt: r.LastSeenAt, ClosedBy: users.of(r.ClosedBy), ClosedAt: r.ClosedAt}
	}
	return out, nil
}

// @Summary List integrity alerts
// @Description Alerts for new, changed or suspicious versions of tool definitions and instruction files that coding agents were given, the last seen first (Enterprise). Without include_unwatched, open alerts for mere changes of tools that are not watched are left out.
// @Tags agent-integrity
// @Produce json
// @Param status query string false "open or approved"
// @Param kind query string false "tool_definition or instruction_file"
// @Param namespace query string false "Edge namespace"
// @Param agent_type query string false "Agent type"
// @Param server query string false "MCP server, exactly"
// @Param name query string false "Tool or file name, exactly"
// @Param include_unwatched query bool false "Also changes of tools that are not watched"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "1 to 100, default 25"
// @Success 200 {object} map[string]interface{} "{data: [IntegrityAlertResponse], meta: IntegrityListMeta}"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /integrity-alerts [get]
// @Security BearerAuth
func (a *API) listIntegrityAlerts(c *gin.Context) {
	meta, offset, ok := integrityPage(c)
	if !ok {
		return
	}
	status, ok := oneOf(c, "status", models.IntegrityAlertOpen, models.IntegrityAlertApproved)
	if !ok {
		return
	}
	kind, ok := oneOf(c, "kind", string(models.IntegrityToolDefinition), string(models.IntegrityInstructionFile))
	if !ok {
		return
	}
	unwatched, ok := oneOf(c, "include_unwatched", "true", "false")
	if !ok {
		return
	}
	rows, total, err := models.ListIntegrityAlerts(a.integrityDB(c), models.IntegrityAlertFilter{Status: status, Kind: models.IntegrityKind(kind),
		Namespace: c.Query("namespace"), AgentType: c.Query("agent_type"), Server: c.Query("server"), Name: c.Query("name"), NotWatched: unwatched == "true"},
		offset, meta.PageSize)
	if err != nil {
		integrityError(c, err)
		return
	}
	out, err := a.integrityAlertResponses(c, rows)
	if err != nil {
		integrityError(c, err)
		return
	}
	meta.TotalCount = total
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta})
}

// integrityAlert is the alert that the route names. Without one it answers.
func (a *API) integrityAlert(c *gin.Context) (alert models.IntegrityAlertView, ok bool) {
	id, ok := parseIDParam(c)
	if !ok {
		return alert, false
	}
	rows, _, err := models.ListIntegrityAlerts(a.integrityDB(c), models.IntegrityAlertFilter{IDs: []uint{id}, NotWatched: true}, 0, 1)
	if err == nil && len(rows) == 0 {
		err = gorm.ErrRecordNotFound
	}
	if err != nil {
		integrityError(c, err)
		return alert, false
	}
	return rows[0], true
}

func (a *API) writeIntegrityAlert(c *gin.Context) {
	alert, ok := a.integrityAlert(c)
	if !ok {
		return
	}
	out, err := a.integrityAlertResponses(c, []models.IntegrityAlertView{alert})
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out[0]})
}

// @Summary Get an integrity alert
// @Tags agent-integrity
// @Produce json
// @Param id path int true "Alert id"
// @Success 200 {object} map[string]IntegrityAlertResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /integrity-alerts/{id} [get]
// @Security BearerAuth
func (a *API) getIntegrityAlert(c *gin.Context) { a.writeIntegrityAlert(c) }

// @Summary Approve the version of an integrity alert
// @Description Closes the alert. The version opens no further alerts, in any session or App of its namespace. Send the flags that the administrator saw: if there is another one that hides text, nothing is approved and the answer is 409 with the flags that are new.
// @Tags agent-integrity
// @Accept json
// @Produce json
// @Param id path int true "Alert id"
// @Param approval body IntegrityApproval false "The flags of the alert or version, as shown"
// @Success 200 {object} map[string]IntegrityAlertResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} IntegrityNewFlagsResponse
// @Router /integrity-alerts/{id}/approve [post]
// @Security BearerAuth
func (a *API) approveIntegrityAlert(c *gin.Context) {
	alert, ok := a.integrityAlert(c)
	if !ok {
		return
	}
	if !a.approveIntegrity(c, alert.Kind, alert.VersionID) {
		return
	}
	// An alert's row has only the version's id, and the retention deletes both.
	audit.ReportChange(c, audit.Change{Names: []string{alert.Server, alert.Name}})
	a.writeIntegrityAlert(c)
}

// @Summary List the sessions of an integrity alert
// @Description Those that had the file under a path that hides something come first, then the last seen first. Up to a limit; the alert says when there were more.
// @Tags agent-integrity
// @Produce json
// @Param id path int true "Alert id"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "1 to 100, default 25"
// @Success 200 {object} map[string]interface{} "{data: [IntegritySessionResponse], meta: IntegrityListMeta}"
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /integrity-alerts/{id}/sessions [get]
// @Security BearerAuth
func (a *API) listIntegrityAlertSessions(c *gin.Context) {
	meta, offset, ok := integrityPage(c)
	if !ok {
		return
	}
	alert, ok := a.integrityAlert(c)
	if !ok {
		return
	}
	// The one over the limit only says that there were more.
	meta.TotalCount = min(alert.Sessions, models.IntegrityAlertSessions)
	var rows []models.IntegrityAlertSession
	var err error
	if limit := min(meta.PageSize, int(meta.TotalCount)-offset); limit > 0 {
		rows, err = models.ListIntegrityAlertSessions(a.integrityDB(c), alert.ID, offset, limit)
	}
	var out []IntegritySessionResponse
	if err == nil {
		out, err = a.integritySessionResponses(c, rows)
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta})
}

func (a *API) integritySessionResponses(c *gin.Context, rows []models.IntegrityAlertSession) ([]IntegritySessionResponse, error) {
	out := make([]IntegritySessionResponse, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	type unitKey struct {
		app, user uint
		session   string
	}
	var users, apps []uint
	var keys []string
	for _, r := range rows {
		users, apps, keys = append(users, r.UserID), append(apps, r.AppID), append(keys, r.SessionID)
	}
	names, err := a.integrityUsers(c, slices.Clone(users))
	if err != nil {
		return nil, err
	}
	db := a.integrityDB(c)
	units := map[unitKey]uint{}
	if authz.Can(c, authz.Read("analytics")) {
		var found []models.WorkUnit
		if err := db.Select("id", "app_id", "user_id", "external_key").
			Where("type = ? AND app_id IN ? AND user_id IN ? AND external_key IN ?", models.WorkUnitSession, apps, users, keys).Find(&found).Error; err != nil {
			return nil, err
		}
		for _, u := range found {
			units[unitKey{u.AppID, u.UserID, u.ExternalKey}] = u.ID
		}
	}
	var traces map[int]agenttracing.CallTrace
	if authz.Can(c, authz.Read("traces")) {
		traces, err = a.traceLinks().AlertTraces(c.Request.Context(), agentTracingViewer(c), rows)
		if err != nil && !errors.Is(err, agenttracing.ErrEnterpriseFeature) && !errors.Is(err, agenttracing.ErrDisabled) {
			return nil, err
		}
	}
	for i, r := range rows {
		out[i] = IntegritySessionResponse{AppID: r.AppID, User: names.of(r.UserID), SessionID: r.SessionID, AgentType: agentgovernance.DisplayName(r.AgentType),
			SeenAt: r.SeenAt, HidingPath: r.HidingPath, Confidence: r.Confidence,
			AgentSessionID: traces[i].SessionID, AgentSpanID: traces[i].SpanID, TraceMissingReason: traces[i].Missing}
		if id := units[unitKey{r.AppID, r.UserID, r.SessionID}]; id != 0 {
			out[i].CodingSessionID = &id
		}
	}
	return out, nil
}

// @Summary Get the text of an integrity alert's version, and of the one before it
// @Description For a tool definition, previous is the approved version. For an instruction file, it is an earlier text of the same path in the same request: the approved one if there is one (approved), and maybe_pasted if the user may have pasted it. Without one, no_comparison says why. Read from the payload that agent tracing captured of a call that had it, for as long as that is kept. state is shown, forbidden (it needs traces read and trace-content read), not_captured, or redacted_or_cut. Hidden characters are written out, such as <U+202E>. Each payload read has an audit record.
// @Tags agent-integrity
// @Produce json
// @Param id path int true "Alert id"
// @Success 200 {object} map[string]IntegrityContentResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /integrity-alerts/{id}/content [get]
// @Security BearerAuth
func (a *API) getIntegrityAlertContent(c *gin.Context) {
	alert, ok := a.integrityAlert(c)
	if !ok {
		return
	}
	viewer := agentTracingViewer(c)
	viewer.CanReadContent = viewer.CanReadContent && authz.Can(c, authz.Read("traces"))
	ctx := c.Request.Context()
	db := a.service.DB.WithContext(ctx)
	read := func(id uint) (content agentintegrity.FileContent, err error) {
		versions, _, err := models.ListIntegrityVersions(db, models.IntegrityVersionFilter{Kind: alert.Kind, ID: id}, 0, 1)
		if err != nil {
			return content, err
		}
		if len(versions) == 0 {
			content.Current.State = agentintegrity.ContentNone // no longer kept
			return content, nil
		}
		if alert.Kind == models.IntegrityInstructionFile {
			return agentintegrity.ReadFileContent(ctx, db, a.agentTracing(), viewer, agentAccessMeta(c), alert.ID, versions[0])
		}
		content.Current, err = agentintegrity.ReadContent(ctx, db, a.agentTracing(), viewer, agentAccessMeta(c), alert.Kind, versions[0])
		return content, err
	}
	current, err := read(alert.VersionID)
	if err != nil {
		integrityError(c, err)
		return
	}
	out := IntegrityContentResponse{Current: current.Current, Previous: current.Earlier, NoComparison: current.NoComparison}
	if alert.PreviousVersionID != nil {
		previous, err := read(*alert.PreviousVersionID)
		if err != nil {
			integrityError(c, err)
			return
		}
		out.Previous = &agentintegrity.EarlierContent{Content: previous.Current, Approved: true}
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func (a *API) integrityVersionResponses(c *gin.Context, kind models.IntegrityKind, rows []models.IntegrityVersionView) ([]IntegrityVersionResponse, error) {
	var ids []uint
	for _, r := range rows {
		ids = append(ids, r.ApprovedBy)
		if r.Watch != nil {
			ids = append(ids, r.Watch.ChangedBy)
		}
	}
	users, err := a.integrityUsers(c, ids)
	if err != nil {
		return nil, err
	}
	out := make([]IntegrityVersionResponse, len(rows))
	for i, r := range rows {
		out[i] = IntegrityVersionResponse{ID: r.ID, IntegritySubject: integritySubject(kind, r.Namespace, r.Server, r.Name, r.WireFormat, r.Watch, users),
			AgentType: agentgovernance.DisplayName(r.AgentType), Confidence: r.Confidence, Status: r.Status, Flags: list(r.Flags),
			FirstSeenAt: r.FirstSeenAt, LastSeenAt: r.LastSeenAt, ApprovedBy: users.of(r.ApprovedBy), ApprovedAt: r.ApprovedAt,
			OtherAgentTypes: displayNames(r.OtherAgentTypes)}
	}
	return out, nil
}

func (a *API) listIntegrityVersions(c *gin.Context, kind models.IntegrityKind) {
	meta, offset, ok := integrityPage(c)
	if !ok {
		return
	}
	status, ok := oneOf(c, "status", string(models.IntegrityPending), string(models.IntegrityApproved))
	if !ok {
		return
	}
	rows, total, err := models.ListIntegrityVersions(a.integrityDB(c), models.IntegrityVersionFilter{Kind: kind, Status: models.IntegrityStatus(status),
		Namespace: c.Query("namespace"), AgentType: c.Query("agent_type"), Server: c.Query("server"), Name: c.Query("name")}, offset, meta.PageSize)
	var out []IntegrityVersionResponse
	if err == nil {
		out, err = a.integrityVersionResponses(c, kind, rows)
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	meta.TotalCount = total
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta})
}

func (a *API) approveIntegrityVersion(c *gin.Context, kind models.IntegrityKind) {
	id, ok := parseIDParam(c)
	if !ok {
		return
	}
	if !a.approveIntegrity(c, kind, id) {
		return
	}
	rows, _, err := models.ListIntegrityVersions(a.integrityDB(c), models.IntegrityVersionFilter{Kind: kind, ID: id}, 0, 1)
	if err == nil && len(rows) == 0 {
		err = gorm.ErrRecordNotFound
	}
	var out []IntegrityVersionResponse
	if err == nil {
		out, err = a.integrityVersionResponses(c, kind, rows)
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out[0]})
}

// @Summary List versions of tool definitions
// @Description Every version of a tool's definition that a coding agent was given, the last seen first (Enterprise). other_agent_types says that another definition of the same tool is approved for other agent types, which an agent type under a new name can hide.
// @Tags agent-integrity
// @Produce json
// @Param status query string false "pending or approved"
// @Param namespace query string false "Edge namespace"
// @Param agent_type query string false "Agent type"
// @Param server query string false "MCP server, exactly"
// @Param name query string false "Tool name, exactly"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "1 to 100, default 25"
// @Success 200 {object} map[string]interface{} "{data: [IntegrityVersionResponse], meta: IntegrityListMeta}"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /tool-definitions [get]
// @Security BearerAuth
func (a *API) listToolDefinitions(c *gin.Context) {
	a.listIntegrityVersions(c, models.IntegrityToolDefinition)
}

// @Summary Approve a version of a tool definition
// @Description Also before it has an alert. An open alert of the version is closed. Send the flags that the administrator saw: if there is another one that hides text, nothing is approved and the answer is 409 with the flags that are new.
// @Tags agent-integrity
// @Accept json
// @Produce json
// @Param id path int true "Version id"
// @Param approval body IntegrityApproval false "The flags of the alert or version, as shown"
// @Success 200 {object} map[string]IntegrityVersionResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} IntegrityNewFlagsResponse
// @Router /tool-definitions/{id}/approve [post]
// @Security BearerAuth
func (a *API) approveToolDefinition(c *gin.Context) {
	a.approveIntegrityVersion(c, models.IntegrityToolDefinition)
}

// @Summary List versions of instruction files
// @Description Every version of an instruction file that a coding agent was given, such as CLAUDE.md, by its base name only, the last seen first (Enterprise).
// @Tags agent-integrity
// @Produce json
// @Param status query string false "pending or approved"
// @Param namespace query string false "Edge namespace"
// @Param name query string false "File name, exactly"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "1 to 100, default 25"
// @Success 200 {object} map[string]interface{} "{data: [IntegrityVersionResponse], meta: IntegrityListMeta}"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /instruction-files [get]
// @Security BearerAuth
func (a *API) listInstructionFiles(c *gin.Context) {
	a.listIntegrityVersions(c, models.IntegrityInstructionFile)
}

// @Summary Approve a version of an instruction file
// @Description Also before it has an alert. An open alert of the version is closed. A path that hides something opens one again. Send the flags that the administrator saw: if there is another one that hides text, nothing is approved and the answer is 409 with the flags that are new.
// @Tags agent-integrity
// @Accept json
// @Produce json
// @Param id path int true "Version id"
// @Param approval body IntegrityApproval false "The flags of the alert or version, as shown"
// @Success 200 {object} map[string]IntegrityVersionResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} IntegrityNewFlagsResponse
// @Router /instruction-files/{id}/approve [post]
// @Security BearerAuth
func (a *API) approveInstructionFile(c *gin.Context) {
	a.approveIntegrityVersion(c, models.IntegrityInstructionFile)
}

// IntegrityWatchInput is the body of PUT /tool-definitions/{id}/watch.
type IntegrityWatchInput struct {
	Watched *bool `json:"watched" binding:"required"`
}

// @Summary Watch a tool, or stop watching it
// @Description The version names the tool: one tool of one server, for one agent type in one namespace. While a tool is not watched, its changes open no alerts, and sessions are not added to the alerts it has; they are not added later either. A definition that hides something still does both, and versions are still stored.
// @Tags agent-integrity
// @Accept json
// @Produce json
// @Param id path int true "Id of a version of the tool's definition"
// @Param watch body IntegrityWatchInput true "Watch"
// @Success 200 {object} map[string]IntegrityWatch
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tool-definitions/{id}/watch [put]
// @Security BearerAuth
func (a *API) setToolWatch(c *gin.Context) {
	id, ok := parseIDParam(c)
	if !ok {
		return
	}
	var in IntegrityWatchInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	before, w, err := models.SetIntegrityToolWatch(a.integrityDB(c), id, *in.Watched, currentUserID(c), time.Now())
	if err != nil {
		integrityError(c, err)
		return
	}
	if before.Watched != w.Watched {
		audit.ReportChange(c, audit.Change{ID: c.Param("id"), Old: &before, New: &w})
	}
	users, err := a.integrityUsers(c, []uint{w.ChangedBy})
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": integrityWatch(w, users)})
}

// @Summary List Apps with too many changes for alerts
// @Description One App can open a limited number of integrity alerts a day. These are open for the Apps that went over it, the last raised first (Enterprise).
// @Tags agent-integrity
// @Produce json
// @Success 200 {object} map[string][]IntegrityLimitResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /integrity-limits [get]
// @Security BearerAuth
func (a *API) listIntegrityLimits(c *gin.Context) {
	var rows []models.IntegrityAlertLimit
	if err := a.integrityDB(c).Where("status = ?", models.IntegrityAlertOpen).
		Order("raised_at DESC, kind, namespace, app_id").Limit(maxIntegrityPage).Find(&rows).Error; err != nil {
		integrityError(c, err)
		return
	}
	out := make([]IntegrityLimitResponse, len(rows))
	for i, r := range rows {
		out[i] = IntegrityLimitResponse{Kind: r.Kind, Namespace: r.Namespace, AppID: r.AppID, Message: r.Message(), Flags: list(r.Flags),
			LeftOut: r.LeftOut, RaisedAt: r.RaisedAt, LastAt: r.LastAt}
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// IntegrityLimitInput is the body of POST /integrity-limits/close.
type IntegrityLimitInput struct {
	Kind      models.IntegrityKind `json:"kind" binding:"required"`
	Namespace string               `json:"namespace" binding:"required"`
	AppID     uint                 `json:"app_id" binding:"required"`
}

// @Summary Close the alert that an App has too many changes
// @Description Too many changes on a later day open it again, and so does the first one that hides something.
// @Tags agent-integrity
// @Accept json
// @Param limit body IntegrityLimitInput true "Which one"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /integrity-limits/close [post]
// @Security BearerAuth
func (a *API) closeIntegrityLimit(c *gin.Context) {
	var in IntegrityLimitInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	closed, err := models.CloseIntegrityAlertLimit(a.integrityDB(c), models.IntegrityLimitKey{Kind: in.Kind, Namespace: in.Namespace, AppID: in.AppID}, currentUserID(c), time.Now())
	if err == nil && !closed {
		err = gorm.ErrRecordNotFound
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: fmt.Sprintf("%s/%s/%d", in.Kind, in.Namespace, in.AppID)})
	c.Status(http.StatusNoContent)
}

// IntegritySettingsInput is the body of PUT /integrity-settings.
type IntegritySettingsInput struct {
	RequireApprovedFiles *bool `json:"require_approved_files" binding:"required"`
}

func writeIntegritySettings(c *gin.Context, s models.LedgerSettings) {
	c.JSON(http.StatusOK, gin.H{"data": IntegritySettingsResponse{RequireApprovedFiles: s.RequireApprovedFiles, LedgerEnabled: s.Enabled}})
}

// @Summary Get the settings of integrity alerts
// @Tags agent-integrity
// @Produce json
// @Success 200 {object} map[string]IntegritySettingsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /integrity-settings [get]
// @Security BearerAuth
func (a *API) getIntegritySettings(c *gin.Context) {
	s, err := ledger.Settings(a.integrityDB(c))
	if err != nil {
		integrityError(c, err)
		return
	}
	writeIntegritySettings(c, s)
}

// @Summary Change the settings of integrity alerts
// @Description With require_approved_files, every version of an instruction file that nobody approved opens an alert when it is seen. Full administrators only (Enterprise).
// @Tags agent-integrity
// @Accept json
// @Produce json
// @Param settings body IntegritySettingsInput true "Settings"
// @Success 200 {object} map[string]IntegritySettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /integrity-settings [put]
// @Security BearerAuth
func (a *API) updateIntegritySettings(c *gin.Context) {
	var in IntegritySettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	before, after, err := ledger.SaveRequireApprovedFiles(a.integrityDB(c), *in.RequireApprovedFiles)
	if err != nil {
		integrityError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: "1", Old: &before, New: &after})
	writeIntegritySettings(c, after)
}
