package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// What the context of coding-agent sessions was made of and what it cost, from
// the context ledger (TAS-105, Enterprise). They are the sessions of
// coding_session_handlers.go, for the same people.

// ledgerNanos is how many units of a ledger cost make one of the currency.
const ledgerNanos = 1e9

// LedgerCoverage says how much of something the context ledger knows.
type LedgerCoverage struct {
	Calls int64 `json:"calls"`
	// CoveredCalls are the calls the breakdown is of. The others cost something
	// too, but what their context was made of is not known.
	CoveredCalls int64 `json:"covered_calls"`
}

// LedgerAmounts are what content took and cost, in one currency.
type LedgerAmounts struct {
	Currency string `json:"currency"`
	// Blocks and Bytes are the content that came in, each counted once.
	Blocks int64 `json:"blocks"`
	Bytes  int64 `json:"bytes"`
	// The tokens and costs are of all calls that sent or produced it.
	UncachedTokens   int64 `json:"uncached_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	// CarriedTokens is the part of the input tokens, and CarriedCost of the cost,
	// in calls after the one that first sent the content.
	CarriedTokens int64 `json:"carried_tokens"`
	// ApportionedTokens is the part of the tokens that is an estimate.
	ApportionedTokens int64   `json:"apportioned_tokens"`
	Cost              float64 `json:"cost"`
	CarriedCost       float64 `json:"carried_cost"`
}

// LedgerUsageRow is what a kind of content took and cost, in one currency.
type LedgerUsageRow struct {
	CategoryID contextledger.CategoryID `json:"category_id" swaggertype:"integer"`
	// Category is the category's stable name and CategoryName the one to show.
	Category     string `json:"category"`
	CategoryName string `json:"category_name"`
	// Tool is the tool the content belongs to, or its MCP server, "" for none.
	// The client chose the name. "(other tools)" are all but the 200 that cost
	// most.
	Tool string `json:"tool"`
	LedgerAmounts
}

// CodingSessionBreakdown is what the context of a session was made of. The
// sessions it started have their own.
type CodingSessionBreakdown struct {
	LedgerCoverage
	Turns           int64 `json:"turns"`
	ReasoningTokens int64 `json:"reasoning_tokens"`
	// Usage is by category, tool and currency.
	Usage []LedgerUsageRow `json:"usage"`
	// UpdatedAt is when this was computed, a few minutes after a call. It is null
	// for a session without a breakdown.
	UpdatedAt *time.Time `json:"updated_at"`
	// RawExpiredOn is the day (YYYY-MM-DD) since when the session's calls and tool
	// calls have no breakdown, null while they can. The session's own has not
	// changed since.
	RawExpiredOn *string `json:"raw_expired_on"`
}

// CodingSessionBreakdownResponse is the breakdown of a session.
type CodingSessionBreakdownResponse struct {
	Data CodingSessionBreakdown `json:"data"`
}

// CodingSessionTurn is a user's prompt and the calls that followed.
type CodingSessionTurn struct {
	// TurnID is the harness's id, or one that starts with "studio-" when it names
	// none.
	TurnID    string    `json:"turn_id"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	LedgerCoverage
	ReasoningTokens int64 `json:"reasoning_tokens"`
	// Usage is by category and currency.
	Usage []LedgerUsageRow `json:"usage"`
}

// CodingSessionTurnList is a page of turns.
type CodingSessionTurnList struct {
	Data []CodingSessionTurn   `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
	LedgerCoverage
	// KeptFrom is the first day (YYYY-MM-DD) whose turns are kept, when the
	// session started before it. Earlier turns are not in the list.
	KeptFrom *string `json:"kept_from"`
}

// LedgerCallUsageRow is a usage row of one call.
type LedgerCallUsageRow struct {
	LedgerUsageRow
	// ClassifiedBy is how the content got its category. It has several entries
	// when that differs within the row, and none for content that was not
	// classified.
	ClassifiedBy []LedgerClassification `json:"classified_by"`
}

// LedgerClassification is a way in which content got its category.
type LedgerClassification struct {
	// Source is rule, model for an answer of the classifier model, or cache for an
	// earlier answer about the same content that was used again.
	Source string `json:"source" enums:"rule,cache,model"`
	// The taxonomy version it was classified by. Content that an earlier call sent
	// keeps the version of that call.
	TaxonomyVersionID uint   `json:"taxonomy_version_id"`
	TaxonomyName      string `json:"taxonomy_name"`
	TaxonomyVersion   int    `json:"taxonomy_version"`
	// The lowest and the highest confidence of the model's answers, from 0 to 1,
	// null for the other sources.
	MinConfidence *float32 `json:"min_confidence"`
	MaxConfidence *float32 `json:"max_confidence"`
}

// CodingSessionCallBreakdown is what the context of a call was made of.
type CodingSessionCallBreakdown struct {
	// Covered is false for a call the ledger does not know.
	Covered         bool  `json:"covered"`
	ReasoningTokens int64 `json:"reasoning_tokens"`
	// Usage is by category, tool and currency.
	Usage []LedgerCallUsageRow `json:"usage"`
	// RawExpiredOn is the day (YYYY-MM-DD) since when the session's calls have no
	// breakdown, null while they can. Covered is then false and says nothing.
	RawExpiredOn *string `json:"raw_expired_on"`
}

// CodingSessionCallBreakdownResponse is the breakdown of a call.
type CodingSessionCallBreakdownResponse struct {
	Data CodingSessionCallBreakdown `json:"data"`
}

// CodingSessionToolCall is a tool call by its result, as the model got it.
type CodingSessionToolCall struct {
	// CallID is the call that first sent the result, null when it is not known.
	CallID *uint     `json:"call_id"`
	Time   time.Time `json:"time"`
	TurnID string    `json:"turn_id"`
	// SubAgent is true for a sub-agent within the session.
	SubAgent bool `json:"sub_agent"`
	// Tool is "" when it is not known. The client chose the name.
	Tool string `json:"tool"`
	// MCPServer is the tool's server, "" for none.
	MCPServer    string                   `json:"mcp_server"`
	CategoryID   contextledger.CategoryID `json:"category_id" swaggertype:"integer"`
	Category     string                   `json:"category"`
	CategoryName string                   `json:"category_name"`
	// Bytes and Tokens are the size of the result. TokensEstimated says that
	// Tokens is a share of a total.
	Bytes           int64 `json:"bytes"`
	Tokens          int64 `json:"tokens"`
	TokensEstimated bool  `json:"tokens_estimated"`
	// CarriedCalls is how many later calls sent the result again, until a
	// compaction or the end of the session, and CarriedTokens what it came to in
	// them.
	CarriedCalls  int64 `json:"carried_calls"`
	CarriedTokens int64 `json:"carried_tokens"`
	// Costs has one entry per currency.
	Costs []CodingSessionToolCallCost `json:"costs"`
	// ScreeningHits is how many of the session's screening hits are of this tool
	// call, of its last 5,000 compliance events. It is null without the permission
	// to read them.
	ScreeningHits *int `json:"screening_hits"`
}

// CodingSessionToolCallCost is what a tool result cost in one currency.
type CodingSessionToolCallCost struct {
	Currency string `json:"currency"`
	// FirstCost is of the call that first sent it, CarriedCost of the later ones.
	FirstCost   float64 `json:"first_cost"`
	CarriedCost float64 `json:"carried_cost"`
}

// CodingSessionToolCallList is a page of tool calls.
type CodingSessionToolCallList struct {
	Data []CodingSessionToolCall `json:"data"`
	Meta CodingSessionPageMeta   `json:"meta"`
	LedgerCoverage
	// RawExpiredOn is the day (YYYY-MM-DD) since when the session's tool calls are
	// gone, null while they are there. The list is then empty.
	RawExpiredOn *string `json:"raw_expired_on"`
}

// CodingSessionScreeningHit is something a filter or guardrail flagged in a
// session. It is flagged again in each later request that has it: that is one
// hit.
type CodingSessionScreeningHit struct {
	Filter string `json:"filter"`
	// EventType is that of the compliance events, for a guardrail "guardrail."
	// and the detector.
	EventType string `json:"event_type"`
	Severity  string `json:"severity"`
	// Action is what the filter did, such as block, redact or quarantine.
	Action string `json:"action"`
	// Requests is how many of the session's requests it was flagged in.
	Requests int64     `json:"requests"`
	FirstAt  time.Time `json:"first_at"`
	LastAt   time.Time `json:"last_at"`
	// EventID is the last of its compliance events (/compliance/events/{id}).
	EventID uint `json:"event_id"`
	// Tool is the tool whose call or result was flagged, "" for anything else or
	// when it is not known.
	Tool string `json:"tool"`
	// ToolCall is that tool call as /tool-calls lists it. It is null when the
	// result never reached the model, or its details are gone.
	ToolCall *CodingSessionHitToolCall `json:"tool_call"`
}

// CodingSessionHitToolCall is the tool call a hit is of. The fields are those of
// CodingSessionToolCall.
type CodingSessionHitToolCall struct {
	CallID    *uint     `json:"call_id"`
	Time      time.Time `json:"time"`
	TurnID    string    `json:"turn_id"`
	SubAgent  bool      `json:"sub_agent"`
	MCPServer string    `json:"mcp_server"`
}

// CodingSessionScreeningHitList is a page of screening hits.
type CodingSessionScreeningHitList struct {
	Data []CodingSessionScreeningHit `json:"data"`
	Meta CodingSessionPageMeta       `json:"meta"`
	// Truncated is true when the session has so many compliance events that the
	// oldest are left out.
	Truncated bool `json:"truncated"`
	// RawExpiredOn is the day (YYYY-MM-DD) since when the tool call of a hit
	// cannot be told, null while it can.
	RawExpiredOn *string `json:"raw_expired_on"`
}

// ledgerSession is the session the path names, in Enterprise Edition.
func (a *API) ledgerSession(c *gin.Context) (unit *models.WorkUnit, key models.SessionKey, ok bool) {
	if !ledgerSettingsEnterprise(c) {
		return nil, key, false
	}
	if unit, ok = a.codingSessionUnit(c); !ok {
		return nil, key, false
	}
	return unit, models.SessionKey{AppID: unit.AppID, UserID: unit.UserID, SessionID: unit.ExternalKey}, true
}

func ledgerReadError(c *gin.Context, err error) {
	if errors.Is(err, ledger.ErrBusy) {
		c.Header("Retry-After", "5")
		jsonError(c, http.StatusServiceUnavailable, "Service Unavailable", "Other requests for call details are being answered. Try again in a few seconds.")
		return
	}
	if c.Request.Context().Err() != nil {
		c.Status(499) // the client has gone
		return
	}
	logger.Errorf("%s %s: %v", c.Request.Method, c.FullPath(), err)
	jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to read the context ledger")
}

func dateOrNull(t *time.Time) *string {
	if t == nil {
		return nil
	}
	day := t.Format(time.DateOnly)
	return &day
}

func ledgerAmounts(currency string, a models.LedgerAmounts) LedgerAmounts {
	return LedgerAmounts{
		Currency: currency, Blocks: a.Blocks, Bytes: a.Bytes, UncachedTokens: a.UncachedTokens, CacheReadTokens: a.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens, OutputTokens: a.OutputTokens, CarriedTokens: a.CarriedTokens,
		ApportionedTokens: a.ApportionedTokens, Cost: float64(a.CostNanos) / ledgerNanos, CarriedCost: float64(a.CarriedCostNanos) / ledgerNanos,
	}
}

func ledgerUsageRows(usage []models.LedgerUsage, byTool bool, names map[contextledger.CategoryID]ledger.CategoryName) []LedgerUsageRow {
	out := []LedgerUsageRow{}
	for _, u := range ledger.GroupUsage(usage, byTool) {
		name := names[u.CategoryID]
		out = append(out, LedgerUsageRow{CategoryID: u.CategoryID, Category: name.Key, CategoryName: name.Name, Tool: u.Tool,
			LedgerAmounts: ledgerAmounts(u.Currency, u.LedgerAmounts)})
	}
	return out
}

var ledgerSources = map[contextledger.Source]string{
	contextledger.SourceRule: "rule", contextledger.SourceCache: "cache", contextledger.SourceModel: "model",
}

func ledgerCallUsageRows(call ledger.Call, names map[contextledger.CategoryID]ledger.CategoryName, taxonomies map[uint]ledger.TaxonomyName) []LedgerCallUsageRow {
	out := []LedgerCallUsageRow{}
	for _, u := range ledgerUsageRows(call.Usage, true, names) {
		row := LedgerCallUsageRow{LedgerUsageRow: u, ClassifiedBy: []LedgerClassification{}}
		for _, w := range call.Classified[ledger.CategoryTool{CategoryID: u.CategoryID, Tool: u.Tool}] {
			taxonomy := taxonomies[w.TaxonomyVersionID]
			row.ClassifiedBy = append(row.ClassifiedBy, LedgerClassification{Source: ledgerSources[w.Source], TaxonomyVersionID: w.TaxonomyVersionID,
				TaxonomyName: taxonomy.Name, TaxonomyVersion: taxonomy.Version, MinConfidence: w.MinConfidence, MaxConfidence: w.MaxConfidence})
		}
		out = append(out, row)
	}
	return out
}

// @Summary Get what a coding-agent session's context was made of
// @Description Tokens and cost of the session by category of content, tool and currency, from the context ledger (Enterprise). The sessions it started are not included. Only covered_calls of the session's calls are in the usage: what the context of the others was made of is not known. Amounts of different currencies must not be added up.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Success 200 {object} CodingSessionBreakdownResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id}/breakdown [get]
// @Security BearerAuth
func (a *API) getCodingSessionBreakdown(c *gin.Context) {
	_, key, ok := a.ledgerSession(c)
	if !ok {
		return
	}
	ctx, db := c.Request.Context(), a.service.DB
	s, err := ledger.ReadSession(ctx, db, key)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	names, err := ledger.CategoryNames(ctx, db, s.TaxonomyVersionID)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, CodingSessionBreakdownResponse{Data: CodingSessionBreakdown{
		LedgerCoverage: LedgerCoverage{s.Calls, s.CoveredCalls}, Turns: s.Turns, ReasoningTokens: s.ReasoningTokens,
		Usage: ledgerUsageRows(s.Usage, true, names), UpdatedAt: s.UpdatedAt, RawExpiredOn: dateOrNull(s.RawExpiredOn),
	}})
}

// @Summary List the turns of a coding-agent session
// @Description The turns of the session, oldest first, each with its tokens and cost by category of content and currency, from the context ledger (Enterprise). Turns are kept for 90 days; kept_from is set when the session has older ones. The sessions it started are not included.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Turns per page (default 25, at most 100)"
// @Success 200 {object} CodingSessionTurnList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id}/turns [get]
// @Security BearerAuth
func (a *API) listCodingSessionTurns(c *gin.Context) {
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	unit, key, ok := a.ledgerSession(c)
	if !ok {
		return
	}
	ctx, db := c.Request.Context(), a.service.DB
	s, err := ledger.ReadSession(ctx, db, key)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	turns, total, err := ledger.ReadTurns(ctx, db, key, (page-1)*size, size)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	names, err := ledger.CategoryNames(ctx, db, s.TaxonomyVersionID)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	out := CodingSessionTurnList{Data: []CodingSessionTurn{}, Meta: CodingSessionPageMeta{TotalCount: total, Page: page, PageSize: size},
		LedgerCoverage: LedgerCoverage{s.Calls, s.CoveredCalls}}
	if from := ledger.TurnsKeptFrom(time.Now()); unit.StartedAt.Before(from) {
		out.KeptFrom = dateOrNull(&from)
	}
	for _, t := range turns {
		out.Data = append(out.Data, CodingSessionTurn{TurnID: t.TurnID, StartedAt: t.StartedAt, EndedAt: t.EndedAt,
			LedgerCoverage: LedgerCoverage{t.Calls, t.CoveredCalls}, ReasoningTokens: t.ReasoningTokens, Usage: ledgerUsageRows(t.Usage, false, names)})
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Get what the context of a coding-agent call was made of
// @Description Tokens and cost of one call by category of content and tool, from the context ledger (Enterprise), and how the content got its category. The call is one that /analytics/coding-sessions/{id}/calls lists. The details are kept for some days: after that, raw_expired_on is set and usage is empty.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param call_id path int true "Call ID"
// @Success 200 {object} CodingSessionCallBreakdownResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Failure 503 {object} models.ErrorResponse "Busy: try again after the seconds in Retry-After"
// @Router /analytics/coding-sessions/{id}/calls/{call_id}/breakdown [get]
// @Security BearerAuth
func (a *API) getCodingSessionCallBreakdown(c *gin.Context) {
	unit, _, ok := a.ledgerSession(c)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(c.Param("call_id"), 10, 32)
	if err != nil {
		analyticsBadRequest(c, "Invalid call ID")
		return
	}
	ctx, db := c.Request.Context(), a.service.DB
	key, err := models.CallSession(db.WithContext(ctx), unit.ID, uint(id))
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	if key == nil {
		jsonError(c, http.StatusNotFound, "Not Found", "Call not found")
		return
	}
	call, err := ledger.ReadCall(ctx, db, *key, uint(id))
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	names, err := ledger.CategoryNames(ctx, db, call.TaxonomyVersionID)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	var versions []uint
	for _, ways := range call.Classified {
		for _, w := range ways {
			versions = append(versions, w.TaxonomyVersionID)
		}
	}
	slices.Sort(versions)
	taxonomies, err := ledger.TaxonomyNames(ctx, db, slices.Compact(versions))
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, CodingSessionCallBreakdownResponse{Data: CodingSessionCallBreakdown{
		Covered: call.CoveredCalls > 0, ReasoningTokens: call.ReasoningTokens,
		Usage: ledgerCallUsageRows(call, names, taxonomies), RawExpiredOn: dateOrNull(call.RawExpiredOn),
	}})
}

// @Summary List the tool calls of a coding-agent session
// @Description The tool results the model got in the session, those that cost most first: size, cost in the call that first sent the result, and cost in the later calls that sent it again, until a compaction or the end of the session. From the context ledger (Enterprise). The details are kept for some days: after that, raw_expired_on is set and the list is empty. The sessions it started are not included. Amounts of different currencies must not be added up.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Tool calls per page (default 25, at most 100)"
// @Success 200 {object} CodingSessionToolCallList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Failure 503 {object} models.ErrorResponse "Busy: try again after the seconds in Retry-After"
// @Router /analytics/coding-sessions/{id}/tool-calls [get]
// @Security BearerAuth
func (a *API) listCodingSessionToolCalls(c *gin.Context) {
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	unit, key, ok := a.ledgerSession(c)
	if !ok {
		return
	}
	var hitsFrom time.Time
	if authz.Can(c, authz.Read("compliance")) {
		hitsFrom = unit.StartedAt
	}
	ctx, db := c.Request.Context(), a.service.DB
	found, err := ledger.ReadToolResults(ctx, db, key, hitsFrom, (page-1)*size, size)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	names, err := ledger.CategoryNames(ctx, db, found.TaxonomyVersionID)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	out := CodingSessionToolCallList{Data: []CodingSessionToolCall{}, Meta: CodingSessionPageMeta{TotalCount: int64(found.Total), Page: page, PageSize: size},
		LedgerCoverage: LedgerCoverage{found.Calls, found.CoveredCalls}, RawExpiredOn: dateOrNull(found.RawExpiredOn)}
	for _, t := range found.Page {
		row := toolCallRow(t, names)
		if !hitsFrom.IsZero() {
			row.ScreeningHits = &t.Hits
		}
		out.Data = append(out.Data, row)
	}
	c.JSON(http.StatusOK, out)
}

// toolCallRow is a tool result without its screening hits.
func toolCallRow(t ledger.ToolResult, names map[contextledger.CategoryID]ledger.CategoryName) CodingSessionToolCall {
	name := names[t.CategoryID]
	row := CodingSessionToolCall{Time: t.At, TurnID: t.TurnID, SubAgent: t.SubAgent, Tool: t.Tool, MCPServer: t.Server,
		CategoryID: t.CategoryID, Category: name.Key, CategoryName: name.Name, Bytes: t.Bytes, Tokens: t.Tokens, TokensEstimated: t.Apportioned,
		CarriedCalls: t.CarriedCalls, CarriedTokens: t.CarriedTokens, Costs: []CodingSessionToolCallCost{}}
	if t.CallID != 0 {
		row.CallID = &t.CallID
	}
	for _, cost := range t.Costs {
		row.Costs = append(row.Costs, CodingSessionToolCallCost{cost.Currency, float64(cost.First) / ledgerNanos, float64(cost.Carried) / ledgerNanos})
	}
	return row
}

// @Summary List what filters and guardrails flagged in a coding-agent session
// @Description The session's compliance events, the last ones first, with those of the same finding put together: an agent sends its whole conversation with every call, so a finding comes again with each one. Blocked requests are included. A script filter's events are there only if the script writes the request_id to their metadata. A guardrail's hit names the tool call whose result was flagged, from the context ledger (Enterprise). It never has the text. Needs the permission to read compliance events as well. The sessions it started are not included.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Hits per page (default 25, at most 100)"
// @Success 200 {object} CodingSessionScreeningHitList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Failure 503 {object} models.ErrorResponse "Busy: try again after the seconds in Retry-After"
// @Router /analytics/coding-sessions/{id}/screening-hits [get]
// @Security BearerAuth
func (a *API) listCodingSessionScreeningHits(c *gin.Context) {
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	if p := authz.Read("compliance"); !authz.Can(c, p) {
		c.JSON(http.StatusForbidden, authz.Denied(p))
		return
	}
	unit, key, ok := a.ledgerSession(c)
	if !ok {
		return
	}
	found, err := ledger.ReadHits(c.Request.Context(), a.service.DB, key, unit.StartedAt)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	total := len(found.Hits)
	out := CodingSessionScreeningHitList{Data: []CodingSessionScreeningHit{}, Meta: CodingSessionPageMeta{TotalCount: int64(total), Page: page, PageSize: size},
		Truncated: found.Truncated, RawExpiredOn: dateOrNull(found.RawExpiredOn)}
	for _, h := range found.Hits[min((page-1)*size, total):min(page*size, total)] {
		row := CodingSessionScreeningHit{Filter: h.Filter, EventType: h.EventType, Severity: h.Severity, Action: h.Action, Requests: h.Requests,
			FirstAt: h.FirstAt, LastAt: h.LastAt, EventID: h.EventID, Tool: h.Tool}
		if r := h.Result; r != nil {
			row.ToolCall = &CodingSessionHitToolCall{Time: r.At, TurnID: r.TurnID, SubAgent: r.SubAgent, MCPServer: r.Server}
			if r.CallID != 0 {
				row.ToolCall.CallID = &r.CallID
			}
		}
		out.Data = append(out.Data, row)
	}
	c.JSON(http.StatusOK, out)
}
