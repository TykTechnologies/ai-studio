package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// LedgerInsight is what a rule found in a coding-agent session.
type LedgerInsight struct {
	ID uint `json:"id"`
	// Rule is resent_tool_result (a large tool result that many later calls sent
	// again) or tool_call_loop (the same tool call with the same result, again and
	// again in one turn). RuleVersion changes with what the rule finds.
	Rule        string `json:"rule"`
	RuleVersion int    `json:"rule_version"`
	// Calls is how many calls it is about, and CallIDs the first 20 of them.
	Calls   int64  `json:"calls"`
	CallIDs []uint `json:"call_ids"`
	// Details are more figures, by rule: tool (the client chose the name) for both,
	// result_tokens for resent_tool_result, turn_id and sub_agent for
	// tool_call_loop.
	Details map[string]any `json:"details"`
	// WastedTokens and WastedCost are estimates: what the result came to in the
	// later calls, or what the calls took that asked for the same again.
	WastedTokens int64 `json:"wasted_tokens"`
	// WastedCost is null when there is none in one currency.
	WastedCost  *float64  `json:"wasted_cost"`
	Currency    string    `json:"currency"`
	FirstCallAt time.Time `json:"first_call_at"`
	LastCallAt  time.Time `json:"last_call_at"`
}

// CodingSessionInsightList are the insights of a session.
type CodingSessionInsightList struct {
	Data []LedgerInsight `json:"data"`
	// Only covered calls are looked at.
	LedgerCoverage
	// UpdatedAt is when the session was last looked at, a few minutes after a call,
	// null when it was not yet.
	UpdatedAt *time.Time `json:"updated_at"`
}

// LedgerSessionInsight is an insight with its session.
type LedgerSessionInsight struct {
	LedgerInsight
	// CodingSessionID is the session's id in /analytics/coding-sessions, null when
	// it is not there any more. Session has the calls of it.
	CodingSessionID *uint          `json:"coding_session_id"`
	Session         LedgerCoverage `json:"session"`
	AppID           uint           `json:"app_id"`
	ProjectID       *uint          `json:"project_id"`
	// AgentTypeID is the agent type in the catalog, "" when it is not known.
	AgentTypeID string `json:"agent_type_id"`
}

// LedgerInsightTotal is what the insights of a rule come to in one currency.
type LedgerInsightTotal struct {
	Rule string `json:"rule"`
	// Currency is "" for insights without a cost in one currency.
	Currency     string  `json:"currency"`
	Insights     int64   `json:"insights"`
	WastedTokens int64   `json:"wasted_tokens"`
	WastedCost   float64 `json:"wasted_cost"`
}

// LedgerInsightList is a page of the insights of a period.
type LedgerInsightList struct {
	Data []LedgerSessionInsight `json:"data"`
	Meta CodingSessionPageMeta  `json:"meta"`
	// Totals are of all pages.
	Totals []LedgerInsightTotal `json:"totals"`
	// The calls of the period, and those that were looked at.
	LedgerCoverage
}

func ledgerInsight(i models.LedgerInsight) LedgerInsight {
	out := LedgerInsight{ID: i.ID, Rule: i.Rule, RuleVersion: i.RuleVersion, CallIDs: []uint{}, Details: map[string]any{}, WastedTokens: i.WastedTokens,
		Currency: i.Currency, FirstCallAt: i.FirstCallAt.UTC(), LastCallAt: i.LastCallAt.UTC()}
	for _, id := range i.EvidenceCallIDs {
		if n, err := strconv.ParseUint(id, 10, 64); err == nil {
			out.CallIDs = append(out.CallIDs, uint(n))
		}
	}
	for k, v := range i.Details {
		if n, ok := v.(float64); ok && k == "calls" {
			out.Calls = int64(n)
			continue
		}
		out.Details[k] = v
	}
	if i.Currency != "" {
		cost := float64(i.WastedCostNanos) / ledgerNanos
		out.WastedCost = &cost
	}
	return out
}

// @Summary List the insights on a coding-agent session
// @Description What fixed rules found in the session, those that waste most first, from the context ledger (Enterprise): large tool results that many later calls sent again, and tool calls repeated in a turn with the same result. The waste is an estimate, and different rules can find the same tokens. Only covered_calls of the session's calls were looked at. The sessions it started are not included.
// @Tags Analytics
// @Produce json
// @Param id path int true "Session ID (id, not session_id)"
// @Success 200 {object} CodingSessionInsightList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/coding-sessions/{id}/insights [get]
// @Security BearerAuth
func (a *API) listCodingSessionInsights(c *gin.Context) {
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
	found, err := ledger.ReadSessionInsights(ctx, db, key)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	out := CodingSessionInsightList{Data: []LedgerInsight{}, LedgerCoverage: LedgerCoverage{s.Calls, s.CoveredCalls}, UpdatedAt: s.UpdatedAt}
	for _, i := range found {
		out.Data = append(out.Data, ledgerInsight(i))
	}
	c.JSON(http.StatusOK, out)
}

// @Summary List the insights on coding-agent sessions
// @Description What fixed rules found in the sessions of coding agents, the latest first, and what it comes to by rule and currency, from the context ledger (Enterprise). An insight is of the UTC day of its last call. The waste is an estimate, and different rules can find the same tokens, so their totals must not be added up, nor amounts of different currencies. Only covered_calls of the calls were looked at.
// @Tags Analytics
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param rule query string false "Only this rule: resent_tool_result or tool_call_loop"
// @Param agent_type_id query string false "Only this agent type of the catalog"
// @Param app_id query int false "Only this App"
// @Param project_id query int false "Only this project; 0 for sessions without one"
// @Param team_id query int false "Only this team; 0 for sessions without one"
// @Param user_id query int false "Only this Studio user; 0 for sessions without a known user"
// @Param page query int false "Page number (default 1)"
// @Param page_size query int false "Insights per page (default 25, at most 100)"
// @Success 200 {object} LedgerInsightList
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/insights [get]
// @Security BearerAuth
func (a *API) listInsights(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	page, size, ok := codingSessionPage(c)
	if !ok {
		return
	}
	f := ledger.InsightFilter{Rule: c.Query("rule")}
	if f.Rule != "" && !ledger.ValidRule(f.Rule) {
		analyticsBadRequest(c, "Unknown rule")
		return
	}
	if f.TotalsFilter, ok = totalsFilter(c); !ok {
		return
	}
	ctx, db := c.Request.Context(), a.service.DB
	calls, err := ledger.ReadTotals(ctx, db, f.TotalsFilter, ledger.ByAgentType)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	found, totals, err := ledger.ReadInsights(ctx, db, f, (page-1)*size, size)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	out := LedgerInsightList{Data: []LedgerSessionInsight{}, Meta: CodingSessionPageMeta{Page: page, PageSize: size}, Totals: []LedgerInsightTotal{},
		LedgerCoverage: LedgerCoverage{calls.Calls, calls.CoveredCalls}}
	for _, t := range totals {
		out.Meta.TotalCount += t.Insights
		out.Totals = append(out.Totals, LedgerInsightTotal{Rule: t.Rule, Currency: t.Currency, Insights: t.Insights, WastedTokens: t.WastedTokens,
			WastedCost: float64(t.WastedCostNanos) / ledgerNanos})
	}
	for _, i := range found {
		s := i.Session
		out.Data = append(out.Data, LedgerSessionInsight{LedgerInsight: ledgerInsight(i.LedgerInsight), CodingSessionID: s.WorkUnitID,
			Session: LedgerCoverage{s.Calls, s.CoveredCalls}, AppID: s.AppID, ProjectID: s.ProjectID, AgentTypeID: s.AgentType})
	}
	c.JSON(http.StatusOK, out)
}
