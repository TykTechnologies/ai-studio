package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Spend anomalies (TAS-64, S3-b): the admin list, detail and actions under
// /api/v1/spend-anomalies, and the owners' view under /common/spend-anomalies.
// Every route is 404 while SPEND_ANOMALIES_ENABLED is off.
//
// Admin visibility (DESIGN "Admin visibility"): spend-anomalies is a global
// resource, so the route gate only says the caller may read anomalies at
// all. An App anomaly is then visible where the caller can read the App
// (its Workspace), an LLM anomaly where the caller can read LLMs, and Team
// and org anomalies, which span Workspaces, only with a global read of
// Apps. A hidden anomaly answers 404 like a missing one. Team anomalies
// exist only while Team scopes are active (Enterprise with a valid
// license); otherwise they are absent from lists and 404 (EC-33).
//
// Owners (portal): an App's owner and its Team's owners see and
// acknowledge the App's anomalies, a Team's owners the Team's
// (spendanomaly.ScopeOwners and Owned); everyone else gets 404.

// spendAnomalySeriesHours is how far the detail's series reaches either side
// of the anomaly's window.
const spendAnomalySeriesHours = 48

// SpendAnomalyAttributes is one anomaly. Amounts are in currency units for
// cost, and in tokens or requests otherwise.
type SpendAnomalyAttributes struct {
	ScopeType       string `json:"scope_type"`
	ScopeID         uint   `json:"scope_id"`
	ScopeName       string `json:"scope_name"`
	ScopeExternalID string `json:"scope_external_id"`
	Currency        string `json:"currency"`
	// Metric is cost, tokens or requests.
	Metric string `json:"metric"`
	// Type is hourly, daily, early_signal or new_spender.
	Type        string    `json:"type"`
	Granularity string    `json:"granularity"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	// Status is open, acknowledged, expected or resolved.
	Status        string   `json:"status"`
	ResolveReason string   `json:"resolve_reason"`
	Severity      string   `json:"severity"`
	Confidence    string   `json:"confidence"`
	Expected      float64  `json:"expected"`
	BandUpper     float64  `json:"band_upper"`
	Floor         float64  `json:"floor"`
	Actual        float64  `json:"actual"`
	Projected     *float64 `json:"projected"`
	// DeviationPct is null for new activity on an idle scope.
	DeviationPct *float64 `json:"deviation_pct"`
	NewActivity  bool     `json:"new_activity"`
	Excess       float64  `json:"excess"`
	Driver       string   `json:"driver"`
	// Contributors are the top 3 by excess, then the largest project and the
	// largest agent type (with their id). For a caller without a global
	// read of Apps, an LLM, Team or org anomaly (traffic from several
	// Workspaces) leaves out the identifying ones (dimensions app, user,
	// on_behalf_of, acting_agent and project); contributors_redacted is then
	// true if any were left out.
	Contributors         []models.SpendAnomalyStoredContributor `json:"contributors"`
	ContributorsRedacted bool                                   `json:"contributors_redacted"`
	RelatedScopes        []models.SpendAnomalyRelatedScope      `json:"related_scopes"`
	Budget               *models.SpendAnomalyBudget             `json:"budget"`
	Unpriced             bool                                   `json:"unpriced"`
	OpenedAt             time.Time                              `json:"opened_at"`
	ResolvedAt           *time.Time                             `json:"resolved_at"`
	UpdatedAt            time.Time                              `json:"updated_at"`
	// ActorID and ActionReason are the last action's (0 and "" for the
	// detector).
	ActorID      uint   `json:"actor_id"`
	ActionReason string `json:"action_reason"`
}

// SpendAnomalyResponse is one anomaly in a list.
type SpendAnomalyResponse struct {
	Type       string                 `json:"type"`
	ID         string                 `json:"id"`
	Attributes SpendAnomalyAttributes `json:"attributes"`
}

// SpendAnomalyLinks open the scope's analytics and request logs filtered to
// the anomaly's window (admin UI paths); empty where there is no such view.
type SpendAnomalyLinks struct {
	Analytics   string `json:"analytics"`
	RequestLogs string `json:"request_logs"`
}

// SpendAnomalyDetailResponse is one anomaly with its hourly series for the
// window ±48 h (actual, and the expected amount and band where a baseline
// was ready), and, on the admin route, its links.
type SpendAnomalyDetailResponse struct {
	SpendAnomalyResponse
	Series []spendanomaly.SeriesPoint `json:"series"`
	Links  *SpendAnomalyLinks         `json:"links,omitempty"`
}

// SpendAnomalyListResponse is a page of anomalies.
type SpendAnomalyListResponse struct {
	Data []SpendAnomalyResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
}

// SpendAnomalyActionInput is the body of PATCH /spend-anomalies/{id}.
type SpendAnomalyActionInput struct {
	Data struct {
		Attributes struct {
			// Action is acknowledge, resolve or expected.
			Action string `json:"action"`
			// Reason is recorded with the action and carried in its event.
			Reason string `json:"reason"`
		} `json:"attributes"`
	} `json:"data"`
}

// SpendAnomalyAcknowledgeInput is the body of POST
// /common/spend-anomalies/{id}/acknowledge (optional).
type SpendAnomalyAcknowledgeInput struct {
	Data struct {
		Attributes struct {
			Reason string `json:"reason"`
		} `json:"attributes"`
	} `json:"data"`
}

// spendAnomalySortFields is the list's sort whitelist.
var spendAnomalySortFields = sortable("id", "opened_at", "updated_at", "window_start", "excess")

// maxSpendAnomalyReason bounds an action's reason.
const maxSpendAnomalyReason = 1000

// spendAnomalyIdentifyingDims are the contributor dimensions that name an
// App, a user, an agent or a project, hidden across Workspaces (spendAnomalyRedaction).
var spendAnomalyIdentifyingDims = []string{spendanomaly.DimApp, spendanomaly.DimUser, spendanomaly.DimOnBehalfOf, spendanomaly.DimActingAgent, spendanomaly.DimProject}

// spendAnomalyRedaction reports, per anomaly, whether its identifying
// contributors are hidden from the caller: anomalies other than an App's
// sum traffic from every Workspace, so only a global read of Apps sees who
// contributed. An App anomaly's contributors are its own traffic. Nil
// (no redaction) for a global reader and for owners, who see only their
// App's and Team's anomalies.
func (a *API) spendAnomalyRedaction(c *gin.Context) func(*models.SpendAnomaly) bool {
	if a.spendAnomalyGlobalRead(c) {
		return nil
	}
	return func(an *models.SpendAnomaly) bool { return an.ScopeType != models.SpendScopeApp }
}

func serializeSpendAnomaly(a *models.SpendAnomaly, redact func(*models.SpendAnomaly) bool) SpendAnomalyResponse {
	scale := spendanomaly.AmountScale(a.Metric)
	attrs := SpendAnomalyAttributes{
		ScopeType: a.ScopeType, ScopeID: a.ScopeID, ScopeName: a.ScopeName, ScopeExternalID: a.ScopeExternalID,
		Currency: a.Currency, Metric: a.Metric, Type: a.Type, Granularity: a.Granularity,
		WindowStart: a.WindowStart.UTC(), WindowEnd: a.WindowEnd.UTC(),
		Status: a.Status, ResolveReason: a.ResolveReason, Severity: a.Severity, Confidence: a.Confidence,
		Expected: a.Expected * scale, BandUpper: a.BandUpper * scale, Floor: a.Floor * scale, Actual: a.Actual * scale,
		DeviationPct: a.DeviationPct, NewActivity: a.DeviationPct == nil, Excess: a.Excess * scale,
		Driver: a.Driver, Contributors: []models.SpendAnomalyStoredContributor{}, RelatedScopes: []models.SpendAnomalyRelatedScope{},
		Budget: a.Budget, Unpriced: a.Unpriced, OpenedAt: a.OpenedAt, ResolvedAt: a.ResolvedAt, UpdatedAt: a.UpdatedAt,
		ActorID: a.ActorID, ActionReason: a.ActionReason,
	}
	if a.Type == models.SpendAnomalyTypeEarlySignal {
		p := a.Projected * scale
		attrs.Projected = &p
	}
	hide := redact != nil && redact(a)
	for _, c := range a.Contributors {
		if hide && slices.Contains(spendAnomalyIdentifyingDims, c.Dimension) {
			attrs.ContributorsRedacted = true
			continue
		}
		c.Expected *= scale
		c.Actual *= scale
		attrs.Contributors = append(attrs.Contributors, c)
	}
	attrs.RelatedScopes = append(attrs.RelatedScopes, a.RelatedScopes...)
	return SpendAnomalyResponse{Type: "spend-anomalies", ID: strconv.FormatUint(uint64(a.ID), 10), Attributes: attrs}
}

// spendAnomalyLinks are the admin UI paths of the scope's analytics and
// request logs over the anomaly's window.
func spendAnomalyLinks(a *models.SpendAnomaly) *SpendAnomalyLinks {
	start, end := a.WindowStart.UTC(), a.WindowEnd.UTC()
	dates := url.Values{}
	dates.Set("start_date", start.Format(time.DateOnly))
	dates.Set("end_date", end.Add(-time.Nanosecond).Format(time.DateOnly))
	logs := url.Values{}
	logs.Set("logs_from", start.Format(time.RFC3339))
	logs.Set("logs_to", end.Format(time.RFC3339))
	id := strconv.FormatUint(uint64(a.ScopeID), 10)
	out := &SpendAnomalyLinks{}
	switch a.ScopeType {
	case models.SpendScopeApp:
		dates.Set("app_id", id)
		out.RequestLogs = "/admin/apps/" + id + "?" + logs.Encode()
	case models.SpendScopeLLM:
		dates.Set("llm_id", id)
		out.RequestLogs = "/admin/llms/" + id + "?" + logs.Encode()
	}
	out.Analytics = "/admin/dash?" + dates.Encode()
	return out
}

// spendAnomalySeries is the evaluator the detail's series is computed with:
// on the API's database, with the stored settings and mutes, so it judges
// each hour as the running detector does.
func (a *API) spendAnomalySeries() *spendanomaly.Evaluator {
	a.spendSeriesOnce.Do(func() {
		db := a.service.DB
		a.spendSeriesEval = spendanomaly.NewEvaluator(spendanomaly.EvaluatorConfig{
			DB: db, Settings: spendanomaly.NewSettingsStore(db), Mutes: spendanomaly.NewMuteStore(db),
			TeamScopeActive: a.teamScopeActive,
		})
	})
	return a.spendSeriesEval
}

// spendAnomalyDetail is the anomaly with its series.
func (a *API) spendAnomalyDetail(c *gin.Context, an *models.SpendAnomaly, links bool, redact func(*models.SpendAnomaly) bool) (SpendAnomalyDetailResponse, error) {
	from := an.WindowStart.Add(-spendAnomalySeriesHours * time.Hour)
	to := an.WindowEnd.Add(spendAnomalySeriesHours * time.Hour)
	series, err := a.spendAnomalySeries().HourlySeries(c.Request.Context(),
		spendanomaly.Key{Type: spendanomaly.ScopeType(an.ScopeType), ID: an.ScopeID}, an.Currency, spendanomaly.Metric(an.Metric), from, to)
	if err != nil {
		return SpendAnomalyDetailResponse{}, err
	}
	out := SpendAnomalyDetailResponse{SpendAnomalyResponse: serializeSpendAnomaly(an, redact), Series: series}
	if links {
		out.Links = spendAnomalyLinks(an)
	}
	return out, nil
}

// spendAnomalyID reads the :id path parameter.
func spendAnomalyID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "invalid anomaly id")
		return 0, false
	}
	return uint(id), true
}

func spendAnomalyNotFound(c *gin.Context) {
	simpleError(c, http.StatusNotFound, "Not Found", spendanomaly.ErrNotFound.Error())
}

// spendAnomalyGlobalRead reports whether the caller reads Apps globally,
// which Team and org anomalies need.
func (a *API) spendAnomalyGlobalRead(c *gin.Context) bool {
	switch a.workspaceCheckMode(c) {
	case workspaceOpen:
		return true
	case workspaceDeny:
		return false
	}
	return authz.Can(c, authz.Read("apps"))
}

// spendAnomalyLLMRead reports whether the caller reads LLMs (a global read
// for read-global resources: anywhere, D4).
func (a *API) spendAnomalyLLMRead(c *gin.Context) bool {
	switch a.workspaceCheckMode(c) {
	case workspaceOpen:
		return true
	case workspaceDeny:
		return false
	}
	return authz.CanAnywhere(c, authz.Read("llms"))
}

// spendAnomalyAdminScope restricts an anomaly query to what the caller may
// see (see the file comment).
func (a *API) spendAnomalyAdminScope(c *gin.Context) func(*gorm.DB) *gorm.DB {
	teamActive := a.teamScopeActive()
	global := a.spendAnomalyGlobalRead(c)
	llms := a.spendAnomalyLLMRead(c)
	// Deleted Apps keep their Workspace for their anomalies' visibility.
	apps := a.service.DB.Unscoped().Model(&models.App{}).Select("id").
		Scopes(a.workspaceListScope(c, "apps", ""))
	return func(db *gorm.DB) *gorm.DB {
		if !teamActive {
			db = db.Where("scope_type <> ?", models.SpendScopeTeam)
		}
		if global {
			return db
		}
		if llms {
			return db.Where("((scope_type = ? AND scope_id IN (?)) OR scope_type = ?)", models.SpendScopeApp, apps, models.SpendScopeLLM)
		}
		return db.Where("scope_type = ? AND scope_id IN (?)", models.SpendScopeApp, apps)
	}
}

// spendAnomalyVisible reports whether the caller may see the anomaly; it
// writes a 500 (and reports false) only when the App's Workspace cannot be
// loaded.
func (a *API) spendAnomalyVisible(c *gin.Context, an *models.SpendAnomaly) bool {
	switch an.ScopeType {
	case models.SpendScopeTeam:
		return a.teamScopeActive() && a.spendAnomalyGlobalRead(c)
	case models.SpendScopeOrg:
		return a.spendAnomalyGlobalRead(c)
	case models.SpendScopeLLM:
		return a.spendAnomalyLLMRead(c)
	case models.SpendScopeApp:
		var app models.App
		err := a.service.DB.WithContext(c.Request.Context()).Unscoped().Select("id", "workspace_id").Take(&app, an.ScopeID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// No App row at all: its Workspace is unknown.
			return a.spendAnomalyGlobalRead(c)
		}
		if err != nil {
			a.spendAnomalyError(c, err)
			return false
		}
		return a.visibleIn(c, "apps", app.WorkspaceID)
	}
	return false
}

// loadSpendAnomaly loads the anomaly the caller may see, or answers 404.
func (a *API) loadSpendAnomaly(c *gin.Context, visible func(*models.SpendAnomaly) bool) (*models.SpendAnomaly, bool) {
	id, ok := spendAnomalyID(c)
	if !ok {
		return nil, false
	}
	var an models.SpendAnomaly
	err := a.service.DB.WithContext(c.Request.Context()).Take(&an, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		spendAnomalyNotFound(c)
		return nil, false
	}
	if err != nil {
		a.spendAnomalyError(c, err)
		return nil, false
	}
	if !visible(&an) {
		if !c.IsAborted() {
			spendAnomalyNotFound(c)
		}
		return nil, false
	}
	return &an, true
}

// spendAnomalyListFilters applies the list's query filters; false means a
// 400 was written.
func (a *API) spendAnomalyListFilters(c *gin.Context, q *gorm.DB) (*gorm.DB, bool) {
	oneOf := func(param string, allowed ...string) (string, bool) {
		v := strings.TrimSpace(c.Query(param))
		if v == "" || slices.Contains(allowed, v) {
			return v, true
		}
		simpleError(c, http.StatusBadRequest, "Bad Request", fmt.Sprintf("%s must be one of %s", param, strings.Join(allowed, ", ")))
		return "", false
	}
	scopes := []string{models.SpendScopeApp, models.SpendScopeLLM, models.SpendScopeOrg}
	if a.teamScopeActive() {
		scopes = []string{models.SpendScopeApp, models.SpendScopeTeam, models.SpendScopeLLM, models.SpendScopeOrg}
	}
	filters := []struct {
		param, column string
		allowed       []string
	}{
		{"scope_type", "scope_type", scopes},
		{"type", "type", []string{models.SpendAnomalyTypeHourly, models.SpendAnomalyTypeDaily, models.SpendAnomalyTypeEarlySignal, models.SpendAnomalyTypeNewSpender}},
		{"severity", "severity", []string{string(detect.SeverityMedium), string(detect.SeverityHigh), string(detect.SeverityCritical)}},
		{"status", "status", []string{models.SpendAnomalyStatusOpen, models.SpendAnomalyStatusAcknowledged, models.SpendAnomalyStatusExpected, models.SpendAnomalyStatusResolved}},
	}
	for _, f := range filters {
		v, ok := oneOf(f.param, f.allowed...)
		if !ok {
			return nil, false
		}
		if v != "" {
			q = q.Where(f.column+" = ?", v)
		}
	}
	if v := c.Query("scope_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", "scope_id must be a number")
			return nil, false
		}
		q = q.Where("scope_id = ?", id)
	}
	// from/to select anomalies whose window overlaps [from, to).
	for _, p := range []struct{ param, cond string }{{"from", "window_end > ?"}, {"to", "window_start < ?"}} {
		v := c.Query(p.param)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", p.param+" must be an RFC 3339 time")
			return nil, false
		}
		q = q.Where(p.cond, t.UTC())
	}
	return q, true
}

// spendAnomalyContributorFilters adds the admin list's filters by project and
// agent type. A project the caller does not see among the contributors
// (spendAnomalyRedaction) does not match: the answer would give it away.
func (a *API) spendAnomalyContributorFilters(c *gin.Context, q *gorm.DB) (*gorm.DB, bool) {
	contributor := spendanomaly.ContributorSQL(q)
	if v := c.Query("project_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil || id == 0 {
			simpleError(c, http.StatusBadRequest, "Bad Request", "project_id must be a project's id")
			return nil, false
		}
		// Whoever reads an App sees its project. Deleted Apps keep theirs.
		cond := "scope_type = ? AND scope_id IN (?)"
		args := []any{models.SpendScopeApp, a.service.DB.Unscoped().Model(&models.App{}).Select("id").Where("project_id = ?", id)}
		if a.spendAnomalyGlobalRead(c) {
			cond += " OR " + contributor
			args = append(args, spendanomaly.DimProject, strconv.FormatUint(id, 10))
		}
		q = q.Where("("+cond+")", args...)
	}
	if v := c.Query("agent_type_id"); v != "" {
		if !agentTypeQueryPattern.MatchString(v) {
			simpleError(c, http.StatusBadRequest, "Bad Request", "Invalid agent_type_id")
			return nil, false
		}
		q = q.Where(contributor, spendanomaly.DimAgentType, v)
	}
	return q, true
}

// listSpendAnomalyPage answers one page of q, sorted by ?sort (default
// newest opened first).
func (a *API) listSpendAnomalyPage(c *gin.Context, q *gorm.DB, redact func(*models.SpendAnomaly) bool) {
	pageSize, pageNumber, all := getPaginationParams(c)
	if c.IsAborted() {
		return
	}
	opts, ok := parseListQuery(c, spendAnomalySortFields)
	if !ok {
		return
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	order := "opened_at DESC, id DESC"
	if opts.Sort != "" {
		dir := " ASC"
		if opts.SortDesc {
			dir = " DESC"
		}
		order = opts.Sort + dir + ", id DESC"
	}
	page := q.Order(order)
	if !all {
		page = page.Limit(pageSize).Offset((pageNumber - 1) * pageSize)
	}
	var rows []models.SpendAnomaly
	if err := page.Find(&rows).Error; err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	var resp SpendAnomalyListResponse
	resp.Data = make([]SpendAnomalyResponse, 0, len(rows))
	for i := range rows {
		resp.Data = append(resp.Data, serializeSpendAnomaly(&rows[i], redact))
	}
	resp.Meta.TotalCount, resp.Meta.PageSize, resp.Meta.PageNumber = total, pageSize, pageNumber
	resp.Meta.TotalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	c.JSON(http.StatusOK, resp)
}

// listSpendAnomalies godoc
// @Summary List spend anomalies
// @Description Anomalies the caller may see, newest opened first: App anomalies in the Workspaces where the caller reads Apps, LLM anomalies with LLM read, and Team and org anomalies with a global read of Apps. Without a global read of Apps, an LLM anomaly's contributors leave out dimensions app, user, on_behalf_of, acting_agent and project (other Workspaces' traffic) and contributors_redacted is true when any were left out. Team anomalies (and scope_type=team) only in Enterprise with a valid license. from and to select anomalies whose window overlaps [from, to). project_id and agent_type_id select anomalies with that project or agent type among their contributors, which anomalies from before those dimensions do not have; project_id also selects the anomalies of Apps that are in the project now, so older ones match too and a moved App counts under its new project. Amounts are in currency units for cost. 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags spend-anomalies
// @Produce json
// @Param scope_type query string false "app, team, llm or org"
// @Param scope_id query int false "Scope id"
// @Param project_id query int false "Only anomalies this project contributed to, and those of its Apps"
// @Param agent_type_id query string false "Only anomalies this agent type of the catalog contributed to"
// @Param type query string false "hourly, daily, early_signal or new_spender"
// @Param severity query string false "medium, high or critical"
// @Param status query string false "open, acknowledged, expected or resolved"
// @Param from query string false "Window overlaps from (RFC 3339)"
// @Param to query string false "Window overlaps until (RFC 3339)"
// @Param sort query string false "opened_at, updated_at, window_start, excess or id; prefix - for descending"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} SpendAnomalyListResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomalies [get]
func (a *API) listSpendAnomalies(c *gin.Context) {
	q := a.service.DB.WithContext(c.Request.Context()).Model(&models.SpendAnomaly{}).Scopes(a.spendAnomalyAdminScope(c))
	q, ok := a.spendAnomalyListFilters(c, q)
	if !ok {
		return
	}
	if q, ok = a.spendAnomalyContributorFilters(c, q); !ok {
		return
	}
	a.listSpendAnomalyPage(c, q, a.spendAnomalyRedaction(c))
}

// getSpendAnomaly godoc
// @Summary Get a spend anomaly
// @Description The anomaly, its hourly series for its window ±48 h (actual, and the expected amount and band upper where a baseline was ready, judged with the current settings), and links to the scope's analytics and request logs over the window. Contributors are redacted as in the list (contributors_redacted). 404 when the anomaly does not exist or is hidden from the caller.
// @Tags spend-anomalies
// @Produce json
// @Param id path int true "Anomaly ID"
// @Success 200 {object} SpendAnomalyDetailResponse
// @Failure 404 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomalies/{id} [get]
func (a *API) getSpendAnomaly(c *gin.Context) {
	an, ok := a.loadSpendAnomaly(c, func(an *models.SpendAnomaly) bool { return a.spendAnomalyVisible(c, an) })
	if !ok {
		return
	}
	out, err := a.spendAnomalyDetail(c, an, true, a.spendAnomalyRedaction(c))
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// actOnSpendAnomaly godoc
// @Summary Acknowledge, resolve or mark a spend anomaly expected
// @Description acknowledge (open only) keeps detection updating the anomaly; resolve closes it (reason manual) and emits cost.anomaly.resolved; expected closes it, keeps its window out of later baselines and stops further alerts for it. Acknowledge and expected emit cost.anomaly.status_changed. Each records the caller and the reason. 409 when the anomaly's status does not allow the action.
// @Tags spend-anomalies
// @Accept json
// @Produce json
// @Param id path int true "Anomaly ID"
// @Param action body SpendAnomalyActionInput true "Action"
// @Success 200 {object} SpendAnomalyResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Security BearerAuth
// @Router /spend-anomalies/{id} [patch]
func (a *API) actOnSpendAnomaly(c *gin.Context) {
	var in SpendAnomalyActionInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	attrs := in.Data.Attributes
	store := a.spendAnomalyStore()
	var act func(ctx context.Context, id, actorID uint, reason string) (*models.SpendAnomaly, error)
	switch attrs.Action {
	case "acknowledge":
		act = store.Acknowledge
	case "resolve":
		act = store.Resolve
	case "expected":
		act = store.MarkExpected
	default:
		simpleError(c, http.StatusBadRequest, "Bad Request", "data.attributes.action must be acknowledge, resolve or expected")
		return
	}
	reason, ok := spendAnomalyReason(c, attrs.Reason)
	if !ok {
		return
	}
	an, ok := a.loadSpendAnomaly(c, func(an *models.SpendAnomaly) bool { return a.spendAnomalyVisible(c, an) })
	if !ok {
		return
	}
	updated, err := act(c.Request.Context(), an.ID, currentUserID(c), reason)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeSpendAnomaly(updated, a.spendAnomalyRedaction(c))})
}

func spendAnomalyReason(c *gin.Context, reason string) (string, bool) {
	reason = strings.TrimSpace(reason)
	if len(reason) > maxSpendAnomalyReason {
		simpleError(c, http.StatusBadRequest, "Bad Request", fmt.Sprintf("data.attributes.reason must be at most %d characters", maxSpendAnomalyReason))
		return "", false
	}
	return reason, true
}

// spendAnomalyOwnedBy reports whether user owns the anomaly's scope (an
// active scope only: Team anomalies need Team scopes active). It writes a
// 500 (and reports false) when the owners cannot be loaded.
func (a *API) spendAnomalyOwnedBy(c *gin.Context, user *models.User, an *models.SpendAnomaly) bool {
	if an.ScopeType == models.SpendScopeTeam && !a.teamScopeActive() {
		return false
	}
	owners, err := spendanomaly.ScopeOwners(c.Request.Context(), a.service.DB,
		spendanomaly.Key{Type: spendanomaly.ScopeType(an.ScopeType), ID: an.ScopeID})
	if err != nil {
		a.spendAnomalyError(c, err)
		return false
	}
	return slices.Contains(owners, user.ID)
}

// listMySpendAnomalies godoc
// @Summary List the anomalies of the scopes the caller owns
// @Description Anomalies of the Apps the caller owns or that belong to a Team they own, and of the Teams they own (Enterprise with a valid license), newest opened first. Takes the filters of the admin list except project_id and agent_type_id. 404 while SPEND_ANOMALIES_ENABLED is off.
// @Tags common
// @Produce json
// @Param scope_type query string false "app or team"
// @Param status query string false "open, acknowledged, expected or resolved"
// @Param type query string false "hourly, daily, early_signal or new_spender"
// @Param severity query string false "medium, high or critical"
// @Param from query string false "Window overlaps from (RFC 3339)"
// @Param to query string false "Window overlaps until (RFC 3339)"
// @Param sort query string false "opened_at, updated_at, window_start, excess or id; prefix - for descending"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} SpendAnomalyListResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/spend-anomalies [get]
func (a *API) listMySpendAnomalies(c *gin.Context) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	owned, err := spendanomaly.Owned(c.Request.Context(), a.service.DB, user.ID)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	if !a.teamScopeActive() {
		owned.Teams = nil
	}
	q := a.service.DB.WithContext(c.Request.Context()).Model(&models.SpendAnomaly{})
	switch {
	case len(owned.Apps) > 0 && len(owned.Teams) > 0:
		q = q.Where("((scope_type = ? AND scope_id IN ?) OR (scope_type = ? AND scope_id IN ?))",
			models.SpendScopeApp, owned.Apps, models.SpendScopeTeam, owned.Teams)
	case len(owned.Apps) > 0:
		q = q.Where("scope_type = ? AND scope_id IN ?", models.SpendScopeApp, owned.Apps)
	case len(owned.Teams) > 0:
		q = q.Where("scope_type = ? AND scope_id IN ?", models.SpendScopeTeam, owned.Teams)
	default:
		q = q.Where("1 = 0")
	}
	q, ok = a.spendAnomalyListFilters(c, q)
	if !ok {
		return
	}
	a.listSpendAnomalyPage(c, q, nil)
}

// getMySpendAnomaly godoc
// @Summary Get an anomaly of a scope the caller owns
// @Description The anomaly and its hourly series for its window ±48 h. 404 unless the caller owns its App or Team.
// @Tags common
// @Produce json
// @Param id path int true "Anomaly ID"
// @Success 200 {object} SpendAnomalyDetailResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/spend-anomalies/{id} [get]
func (a *API) getMySpendAnomaly(c *gin.Context) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	an, ok := a.loadSpendAnomaly(c, func(an *models.SpendAnomaly) bool { return a.spendAnomalyOwnedBy(c, user, an) })
	if !ok {
		return
	}
	out, err := a.spendAnomalyDetail(c, an, false, nil)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// acknowledgeMySpendAnomaly godoc
// @Summary Acknowledge an anomaly of a scope the caller owns
// @Description Marks an open anomaly acknowledged with the caller as the actor, and emits cost.anomaly.status_changed. Resolving and marking expected are for administrators. 404 unless the caller owns its App or Team; 409 when it is not open.
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "Anomaly ID"
// @Param body body SpendAnomalyAcknowledgeInput false "Reason"
// @Success 200 {object} SpendAnomalyResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/spend-anomalies/{id}/acknowledge [post]
func (a *API) acknowledgeMySpendAnomaly(c *gin.Context) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	var in SpendAnomalyAcknowledgeInput
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
			return
		}
	}
	reason, ok := spendAnomalyReason(c, in.Data.Attributes.Reason)
	if !ok {
		return
	}
	an, ok := a.loadSpendAnomaly(c, func(an *models.SpendAnomaly) bool { return a.spendAnomalyOwnedBy(c, user, an) })
	if !ok {
		return
	}
	updated, err := a.spendAnomalyStore().Acknowledge(c.Request.Context(), an.ID, user.ID, reason)
	if err != nil {
		a.spendAnomalyError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeSpendAnomaly(updated, nil)})
}
