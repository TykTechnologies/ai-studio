package api

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What recorded calls of coding agents would have cost with something changed
// (TAS-106, Enterprise). A run is calculated in the background, belongs to who
// asked for it, and can be shared with everybody who may read the analytics. Those
// read the figures of all Apps: analytics:read is not given for a Workspace or a
// project, so a shared run shows nobody more than the other analytics do.

// WhatIfInput asks for a run: over sessions, or over a period.
type WhatIfInput struct {
	Name   string `json:"name"`
	Shared bool   `json:"shared"`
	// SessionIDs are ids of coding-agent sessions, at most 20.
	SessionIDs []uint `json:"session_ids"`
	// StartDate and EndDate are UTC days (YYYY-MM-DD), both included, at most 90.
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	// ProjectID and AgentTypeID narrow a period. Project 0 is no project.
	ProjectID   *uint              `json:"project_id"`
	AgentTypeID string             `json:"agent_type_id"`
	Levers      []WhatIfLeverInput `json:"levers"`
}

// WhatIfLeverInput is a change to calculate with.
type WhatIfLeverInput struct {
	// ID is truncate_tool_results (max_tokens), unused_mcp_tools, model_routing
	// (from, to_vendor, to_model), cache_lifetime (minutes: 5 or 60), budget
	// (amount, per: day or month), tool_rule (rule: mcp:server/tool as in a policy,
	// outcome: deny or ask) or compression, which is not available yet.
	ID     string         `json:"id"`
	Params map[string]any `json:"params"`
}

// WhatIfUpdate renames a run or changes whether it is shared.
type WhatIfUpdate struct {
	Name   *string `json:"name"`
	Shared *bool   `json:"shared"`
}

// WhatIfFigures are what calls took and cost, all but Calls only of the covered
// ones.
type WhatIfFigures struct {
	LedgerCoverage
	UncachedTokens   int64   `json:"uncached_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	Cost             float64 `json:"cost"`
	// LeftOut is the part of the scope that is in none of these figures.
	LeftOut []WhatIfMissing `json:"left_out"`
}

// WhatIfMissing are calls that are not in a figure.
type WhatIfMissing struct {
	// SessionID is null for calls of a period, and for a session whose breakdown
	// is gone.
	SessionID *uint `json:"session_id"`
	Calls     int64 `json:"calls"`
	// Reason is raw_expired, session_gone or currency.
	Reason models.WhatIfReason `json:"reason" swaggertype:"string"`
}

// WhatIfLeverResult is what a lever comes to. The savings of two levers do not
// add up.
type WhatIfLeverResult struct {
	ID     string         `json:"id"`
	Params map[string]any `json:"params"`
	// Level is the data it is calculated from: rollup, ledger or payload.
	Level contextledger.Level `json:"level" swaggertype:"string"`
	// Skipped is why it was not applied, "" when it was: not_available,
	// needs_sessions, needs_period, no_calls, model_not_used, no_mcp_tools,
	// cache_split, no_price, no_cache_lifetime, raw_expired, too_many_tools,
	// currency, session_gone, row_limit or time_limit. It has no figures then.
	Skipped models.WhatIfReason `json:"skipped" swaggertype:"string"`
	// QualityUnknown says that nothing here tells whether the answers would do.
	QualityUnknown bool `json:"quality_unknown"`
	// Baseline is what Projected compares with. It can have fewer calls than the
	// run's.
	Baseline  *WhatIfFigures `json:"baseline"`
	Projected *WhatIfFigures `json:"projected"`
	// Items are the first 50 of ItemCount tools or MCP servers that would save
	// most, or days on which a budget was reached.
	Items     []WhatIfResultItem `json:"items"`
	ItemCount int                `json:"item_count"`
	// Matches is the result of tool_rule, which has no figures, and null for others.
	Matches *WhatIfMatches `json:"matches"`
	// MatchesWithheld says that the matches were found in captured content, which
	// the caller may not read.
	MatchesWithheld bool `json:"matches_withheld"`
}

// WhatIfMatches are the recorded tool calls that a rule of a policy matches.
type WhatIfMatches struct {
	// Calls are the model calls of the scope, and CheckedCalls those whose tool
	// calls are known. The other numbers are only of these.
	Calls        int64 `json:"calls"`
	CheckedCalls int64 `json:"checked_calls"`
	// ToolCalls are calls of the rule's kind. NotEvaluable are those that the rule
	// may match: the records do not tell. They are not in Matched.
	ToolCalls    int64 `json:"tool_calls"`
	Matched      int64 `json:"matched"`
	NotEvaluable int64 `json:"not_evaluable"`
	// Reasons say why, for each of the NotEvaluable. For input_not_captured,
	// input_truncated, input_redacted, place_unknown and calls_inside, the hook on the
	// developer's machine knows what is missing here. For hook_undecided it does not
	// either: the call runs, and with a rule that is fail-closed it is blocked. For
	// no_hook, no hook sees the call. For agent_unknown, the call does not say which
	// agent it is from, so that is not known.
	Reasons []WhatIfUnclear `json:"reasons"`
	// Incomplete is why some calls were not checked: raw_expired, session_gone,
	// row_limit or time_limit. Then there can be more matches.
	Incomplete []models.WhatIfReason `json:"incomplete" swaggertype:"array,string"`
	// Sessions are the 50 of SessionCount with most matches.
	Sessions     []WhatIfMatchedSession `json:"sessions"`
	SessionCount int                    `json:"session_count"`
}

// WhatIfUnclear are tool calls that a rule cannot be decided for.
type WhatIfUnclear struct {
	Reason models.WhatIfReason `json:"reason" swaggertype:"string"`
	Calls  int64               `json:"calls"`
}

// WhatIfMatchedSession is a session with tool calls that a rule matches, or may
// match.
type WhatIfMatchedSession struct {
	// SessionID is null for a session whose breakdown is gone or not made yet.
	SessionID    *uint `json:"session_id"`
	Matched      int64 `json:"matched"`
	NotEvaluable int64 `json:"not_evaluable"`
	// Calls are the last 50 of them, newest first.
	Calls []WhatIfMatchedCall `json:"calls"`
}

// WhatIfMatchedCall is a tool call that a model asked for.
type WhatIfMatchedCall struct {
	CallID       uint      `json:"call_id"` // of the model call
	At           time.Time `json:"at"`
	Tool         string    `json:"tool"`
	NotEvaluable bool      `json:"not_evaluable"`
}

// WhatIfResultItem is what a lever saves on a tool or MCP server, or what was
// spent over a budget from a day on.
type WhatIfResultItem struct {
	Name   string  `json:"name"`
	Blocks int64   `json:"blocks"`
	Tokens int64   `json:"tokens"`
	Cost   float64 `json:"cost"`
}

// WhatIfPrice is a model price as it was when the run was calculated. 0 is a
// price that was not set.
type WhatIfPrice struct {
	ModelName      string  `json:"model_name"`
	Vendor         string  `json:"vendor"`
	CPT            float64 `json:"cpt"`               // for each output token
	CPIT           float64 `json:"cpit"`              // for each input token
	CacheWritePT   float64 `json:"cache_write_pt"`    // for each token kept for 5 minutes (OpenAI: 30 minutes)
	CacheWrite1hPT float64 `json:"cache_write_1h_pt"` // for each token kept for an hour (OpenAI: 12 hours)
	CacheReadPT    float64 `json:"cache_read_pt"`     // for each token
	Currency       string  `json:"currency"`
}

// WhatIfRun is a saved run. All its figures are estimates.
type WhatIfRun struct {
	ID            uint   `json:"id"`
	Name          string `json:"name"`
	CreatedBy     uint   `json:"created_by"`
	CreatedByName string `json:"created_by_name"`
	// Own is true for the caller's own runs, which only they can change.
	Own    bool `json:"own"`
	Shared bool `json:"shared"`
	// Status is running, done or failed, and Error why it failed.
	Status     models.WhatIfStatus `json:"status" swaggertype:"string"`
	Error      string              `json:"error"`
	CreatedAt  time.Time           `json:"created_at"`
	FinishedAt *time.Time          `json:"finished_at"`

	SessionIDs  []uint  `json:"session_ids"`
	StartDate   *string `json:"start_date"`
	EndDate     *string `json:"end_date"`
	ProjectID   *uint   `json:"project_id"`
	ProjectName string  `json:"project_name"`
	AgentTypeID string  `json:"agent_type_id"`

	Currency string `json:"currency"`
	// Baseline is null until the run is done.
	Baseline *WhatIfFigures      `json:"baseline"`
	Levers   []WhatIfLeverResult `json:"levers"`
	// Prices are the model prices the run was calculated with, for callers who may
	// read model prices. It is empty when no lever needed one, and until the run is
	// done.
	Prices []WhatIfPrice `json:"prices"`
	// PricesWithheld says that the run has prices, and that the caller may not read
	// model prices.
	PricesWithheld bool `json:"prices_withheld"`
}

// WhatIfRunResponse is one run.
type WhatIfRunResponse struct {
	Data WhatIfRun `json:"data"`
}

// WhatIfRunList is a page of runs, without prices and the items of their levers.
type WhatIfRunList struct {
	Data []WhatIfRun           `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
	// RetentionDays is how many days the details of calls are kept that some
	// levers need.
	RetentionDays int `json:"retention_days"`
}

const maxWhatIfName = 200

func whatIfName(c *gin.Context, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxWhatIfName {
		analyticsBadRequest(c, "name must have 1 to 200 characters")
		return "", false
	}
	return name, true
}

// whatIfRun is the run the path names, when the caller may see it. With own it has
// to be the caller's; with orAdmin a full administrator may too.
func (a *API) whatIfRun(c *gin.Context, own, orAdmin bool) (run models.WhatIfResult, ok bool) {
	if !ledgerSettingsEnterprise(c) {
		return run, false
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		analyticsBadRequest(c, "Invalid run ID")
		return run, false
	}
	me := currentUserID(c)
	err = a.service.DB.WithContext(c.Request.Context()).Where("id = ? AND (created_by = ? OR shared = ?)", id, me, true).First(&run).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", "What-if run not found")
		return run, false
	case err != nil:
		ledgerReadError(c, err)
		return run, false
	case own && run.CreatedBy != me && !(orAdmin && authz.Can(c, authz.FullAdmin)):
		jsonError(c, http.StatusForbidden, "Forbidden", "This what-if run is another user's")
		return run, false
	}
	return run, true
}

// whatIfScope reads the scope of a run.
func (a *API) whatIfScope(c *gin.Context, in WhatIfInput) (scope models.WhatIfScope, ok bool) {
	scope.ProjectID, scope.AgentType = in.ProjectID, in.AgentTypeID
	if in.AgentTypeID != "" && !agentTypeQueryPattern.MatchString(in.AgentTypeID) {
		analyticsBadRequest(c, "Invalid agent_type_id")
		return scope, false
	}
	if in.StartDate != "" || in.EndDate != "" {
		from, err := time.Parse(time.DateOnly, in.StartDate)
		to, err2 := time.Parse(time.DateOnly, in.EndDate)
		if err != nil || err2 != nil {
			analyticsBadRequest(c, "start_date and end_date must be days (YYYY-MM-DD)")
			return scope, false
		}
		to = to.AddDate(0, 0, 1)
		scope.From, scope.To = &from, &to
	}
	if len(in.SessionIDs) == 0 {
		return scope, true
	}
	if len(in.SessionIDs) > maxCodingSessionPage { // CheckWhatIf has the real limit
		analyticsBadRequest(c, "Too many sessions")
		return scope, false
	}
	var rollups []models.LedgerSessionRollup
	if err := a.service.DB.WithContext(c.Request.Context()).Select("id", "work_unit_id").Where("work_unit_id IN ?", in.SessionIDs).Find(&rollups).Error; err != nil {
		ledgerReadError(c, err)
		return scope, false
	}
	for _, id := range in.SessionIDs {
		i := slices.IndexFunc(rollups, func(r models.LedgerSessionRollup) bool { return *r.WorkUnitID == id })
		if i < 0 {
			analyticsBadRequest(c, "Session "+strconv.FormatUint(uint64(id), 10)+" has no breakdown")
			return scope, false
		}
		scope.SessionRollupIDs = append(scope.SessionRollupIDs, rollups[i].ID)
	}
	return scope, true
}

// whatIfRuns adds names and the ids of sessions to runs. Without details, prices
// and items are left out.
func (a *API) whatIfRuns(c *gin.Context, runs []models.WhatIfResult, details bool) ([]WhatIfRun, error) {
	db := a.service.DB.WithContext(c.Request.Context())
	var users, projects, rollupIDs []uint
	for _, r := range runs {
		users = append(users, r.CreatedBy)
		if r.Scope.ProjectID != nil && *r.Scope.ProjectID != 0 {
			projects = append(projects, *r.Scope.ProjectID)
		}
		rollupIDs = append(rollupIDs, r.Scope.SessionRollupIDs...)
		for _, l := range r.Levers {
			if details && l.Matches != nil {
				for _, s := range l.Matches.Sessions {
					rollupIDs = append(rollupIDs, s.SessionRollupID)
				}
			}
		}
	}
	userNames, err := models.AgentTraceNames(db, "user", users)
	if err != nil {
		return nil, err
	}
	projectNames, err := models.AgentTraceNames(db, "project", projects)
	if err != nil {
		return nil, err
	}
	sessions := map[uint]uint{}
	if len(rollupIDs) > 0 {
		var rollups []models.LedgerSessionRollup
		if err := db.Select("id", "work_unit_id").Where("id IN ? AND work_unit_id IS NOT NULL", rollupIDs).Find(&rollups).Error; err != nil {
			return nil, err
		}
		for _, r := range rollups {
			sessions[r.ID] = *r.WorkUnitID
		}
	}
	figures := func(t *models.WhatIfTotals) *WhatIfFigures {
		if t == nil {
			return nil
		}
		f := &WhatIfFigures{LedgerCoverage: LedgerCoverage{t.Calls, t.CoveredCalls}, UncachedTokens: t.UncachedTokens, CacheReadTokens: t.CacheReadTokens,
			CacheWriteTokens: t.CacheWriteTokens, OutputTokens: t.OutputTokens, Cost: float64(t.CostNanos) / ledgerNanos, LeftOut: []WhatIfMissing{}}
		for _, l := range t.LeftOut {
			m := WhatIfMissing{Calls: l.Calls, Reason: l.Reason}
			if id, ok := sessions[l.SessionRollupID]; ok {
				m.SessionID = &id
			}
			f.LeftOut = append(f.LeftOut, m)
		}
		return f
	}
	matches := func(m *models.WhatIfMatches) *WhatIfMatches {
		if m == nil {
			return nil
		}
		o := &WhatIfMatches{Calls: m.Calls, CheckedCalls: m.CheckedCalls, ToolCalls: m.ToolCalls, Matched: m.Matched, NotEvaluable: m.NotEvaluable,
			Incomplete: append([]models.WhatIfReason{}, m.Incomplete...), Reasons: []WhatIfUnclear{}, Sessions: []WhatIfMatchedSession{}, SessionCount: m.SessionCount}
		for _, r := range m.Reasons {
			o.Reasons = append(o.Reasons, WhatIfUnclear(r))
		}
		if !details {
			return o
		}
		for _, s := range m.Sessions {
			one := WhatIfMatchedSession{Matched: s.Matched, NotEvaluable: s.NotEvaluable, Calls: []WhatIfMatchedCall{}}
			if id, ok := sessions[s.SessionRollupID]; ok {
				one.SessionID = &id
			}
			for _, call := range s.Calls {
				one.Calls = append(one.Calls, WhatIfMatchedCall{call.RecordID, call.At, call.Tool, call.NotEvaluable})
			}
			o.Sessions = append(o.Sessions, one)
		}
		return o
	}
	out := make([]WhatIfRun, len(runs))
	for i, r := range runs {
		run := WhatIfRun{ID: r.ID, Name: r.Name, CreatedBy: r.CreatedBy, CreatedByName: userNames[r.CreatedBy], Own: r.CreatedBy == currentUserID(c), Shared: r.Shared,
			Status: r.Status, Error: r.Error, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt, SessionIDs: []uint{}, StartDate: dateOrNull(r.Scope.From),
			ProjectID: r.Scope.ProjectID, AgentTypeID: r.Scope.AgentType, Currency: r.Currency, Levers: []WhatIfLeverResult{}, Prices: []WhatIfPrice{}}
		if r.Scope.To != nil {
			last := r.Scope.To.AddDate(0, 0, -1)
			run.EndDate = dateOrNull(&last)
		}
		if r.Scope.ProjectID != nil {
			run.ProjectName = projectNames[*r.Scope.ProjectID]
		}
		for _, id := range r.Scope.SessionRollupIDs {
			if session, ok := sessions[id]; ok {
				run.SessionIDs = append(run.SessionIDs, session)
			}
		}
		if r.Status == models.WhatIfDone {
			run.Baseline = figures(&runs[i].Baseline)
		}
		if details && r.Status == models.WhatIfDone && !authz.Can(c, authz.Read("model-prices")) {
			run.PricesWithheld = len(r.Prices) > 0
		} else if details && r.Status == models.WhatIfDone {
			for _, p := range r.Prices {
				run.Prices = append(run.Prices, WhatIfPrice{p.ModelName, p.Vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, p.CacheReadPT, cmp.Or(p.Currency, "USD")})
			}
		}
		for _, l := range r.Levers {
			withheld := l.Matches != nil && l.Level == contextledger.LevelPayload && !authz.Can(c, ledger.ReadContent)
			if withheld {
				l.Matches = nil
			}
			lever := WhatIfLeverResult{ID: l.ID, Params: l.Params, Level: l.Level, Skipped: l.Skipped, QualityUnknown: l.QualityUnknown,
				Baseline: figures(l.Baseline), Projected: figures(l.Projected), Items: []WhatIfResultItem{}, ItemCount: l.ItemCount, Matches: matches(l.Matches), MatchesWithheld: withheld}
			if details {
				for _, item := range l.Items {
					lever.Items = append(lever.Items, WhatIfResultItem{item.Name, item.Blocks, item.Tokens, float64(item.CostNanos) / ledgerNanos})
				}
			}
			run.Levers = append(run.Levers, lever)
		}
		out[i] = run
	}
	return out, nil
}

func (a *API) answerWhatIfRun(c *gin.Context, status int, run models.WhatIfResult) {
	out, err := a.whatIfRuns(c, []models.WhatIfResult{run}, true)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	c.JSON(status, WhatIfRunResponse{Data: out[0]})
}

// @Summary Calculate what coding agents' calls would have cost with something changed
// @Description Calculates each lever on its own from the recorded calls of some sessions or of a period, in the background and without any call to a model (Enterprise). Read the run until its status is no longer running. All figures are estimates, only of the covered calls. A user can have one run calculated at a time. A tool_rule about commands or files reads captured content: it needs trace-content read, and the reads are audited.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param run body WhatIfInput true "Scope and levers"
// @Success 202 {object} WhatIfRunResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 409 {object} models.ErrorResponse "The caller's last run is not done yet"
// @Failure 500 {object} models.ErrorResponse
// @Failure 503 {object} models.ErrorResponse "Agent tracing is off, or the audit trail cannot record the reads"
// @Router /analytics/what-if [post]
// @Security BearerAuth
func (a *API) createWhatIfRun(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	var in WhatIfInput
	if err := c.ShouldBindJSON(&in); err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	name, ok := whatIfName(c, in.Name)
	if !ok {
		return
	}
	scope, ok := a.whatIfScope(c, in)
	if !ok {
		return
	}
	if !a.mayReadContent(c, in.Levers) {
		return
	}
	run := models.WhatIfResult{Name: name, CreatedBy: currentUserID(c), Shared: in.Shared, ProjectID: scope.ProjectID, Scope: scope}
	for _, l := range in.Levers {
		run.Levers = append(run.Levers, models.WhatIfLever{ID: l.ID, Params: l.Params})
	}
	err := ledger.AddWhatIf(a.service.DB.WithContext(c.Request.Context()), &run)
	switch {
	case errors.Is(err, ledger.ErrInvalidWhatIf):
		analyticsBadRequest(c, err.Error())
	case errors.Is(err, ledger.ErrWhatIfRunning):
		jsonError(c, http.StatusConflict, "Conflict", "Your last what-if run is still being calculated. Try again when it is done.")
	case err != nil:
		ledgerReadError(c, err)
	default:
		a.answerWhatIfRun(c, http.StatusAccepted, run)
	}
}

// mayReadContent answers the request if levers need captured content and the caller
// may not read it, or nobody can.
func (a *API) mayReadContent(c *gin.Context, in []WhatIfLeverInput) bool {
	levers := make([]models.WhatIfLever, len(in))
	for i, l := range in {
		levers[i] = models.WhatIfLever{ID: l.ID, Params: l.Params}
	}
	if !ledger.ReadsContent(levers) {
		return true
	}
	if !authz.Can(c, ledger.ReadContent) {
		c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(ledger.ReadContent))
		return false
	}
	err := error(agenttracing.ErrDisabled)
	if reader, ok := a.agentTracing().(agenttracing.ToolInputReader); ok {
		err = reader.ToolInputs(c.Request.Context(), agentTracingViewer(c), 0, nil, "", agentAccessMeta(c), nil)
	}
	if err != nil {
		respondAgentContent(c, nil, err)
		return false
	}
	return true
}

// @Summary List what-if runs
// @Description The caller's own runs and those that others shared, newest first (Enterprise). Prices and the items of the levers are empty here.
// @Tags Analytics
// @Produce json
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Runs per page (default 25, at most 100)"
// @Success 200 {object} WhatIfRunList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/what-if [get]
// @Security BearerAuth
func (a *API) listWhatIfRuns(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	mine := func() *gorm.DB {
		return a.service.DB.WithContext(c.Request.Context()).Model(&models.WhatIfResult{}).Where("created_by = ? OR shared = ?", currentUserID(c), true)
	}
	out := WhatIfRunList{Meta: CodingSessionPageMeta{Page: page, PageSize: size}}
	var runs []models.WhatIfResult
	err := mine().Count(&out.Meta.TotalCount).Error
	if err == nil {
		err = mine().Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&runs).Error
	}
	if err == nil {
		out.Data, err = a.whatIfRuns(c, runs, false)
	}
	if err == nil {
		var s models.LedgerSettings
		s, err = ledger.Settings(a.service.DB.WithContext(c.Request.Context()))
		out.RetentionDays = s.RetentionDays
	}
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Get a what-if run
// @Description One of the caller's own runs, or one that is shared (Enterprise). Its prices are only for callers who may read model prices.
// @Tags Analytics
// @Produce json
// @Param id path int true "Run ID"
// @Success 200 {object} WhatIfRunResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/what-if/{id} [get]
// @Security BearerAuth
func (a *API) getWhatIfRun(c *gin.Context) {
	if run, ok := a.whatIfRun(c, false, false); ok {
		a.answerWhatIfRun(c, http.StatusOK, run)
	}
}

// @Summary Rename or share a what-if run
// @Description Only the user who made the run can change it (Enterprise). A shared run is visible to everybody who may read the analytics.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param id path int true "Run ID"
// @Param run body WhatIfUpdate true "What to change"
// @Success 200 {object} WhatIfRunResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/what-if/{id} [patch]
// @Security BearerAuth
func (a *API) updateWhatIfRun(c *gin.Context) {
	run, ok := a.whatIfRun(c, true, false)
	if !ok {
		return
	}
	var in WhatIfUpdate
	if err := c.ShouldBindJSON(&in); err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	if in.Name != nil {
		if run.Name, ok = whatIfName(c, *in.Name); !ok {
			return
		}
	}
	if in.Shared != nil {
		run.Shared = *in.Shared
	}
	// The run can be done meanwhile: only these two columns.
	if err := a.service.DB.WithContext(c.Request.Context()).Model(&run).Select("name", "shared").Updates(&run).Error; err != nil {
		ledgerReadError(c, err)
		return
	}
	a.answerWhatIfRun(c, http.StatusOK, run)
}

// @Summary Delete a what-if run
// @Description The user who made the run can delete it, and a full administrator a shared one (Enterprise).
// @Tags Analytics
// @Param id path int true "Run ID"
// @Success 204
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/what-if/{id} [delete]
// @Security BearerAuth
func (a *API) deleteWhatIfRun(c *gin.Context) {
	run, ok := a.whatIfRun(c, true, true)
	if !ok {
		return
	}
	if err := a.service.DB.WithContext(c.Request.Context()).Delete(&run).Error; err != nil {
		ledgerReadError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
