package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// LedgerTotalsRow is what one agent type, category or tool took and cost.
type LedgerTotalsRow struct {
	// Key is the agent type's id in the catalog, the category's stable name or the
	// tool. It is "" for an agent type that is not known and for what belongs to
	// no tool. A tool's name is the client's, or its MCP server's; "(other tools)"
	// are all but the 200 that cost most.
	Key string `json:"key"`
	// Name is the name to show of a category, else the key.
	Name string `json:"name"`
	// Coverage is there by agent type only: a call has several categories and tools.
	Coverage *LedgerCoverage `json:"coverage,omitempty"`
	// Usage has one entry per currency, and none when no call is covered.
	Usage []LedgerAmounts `json:"usage"`
}

// LedgerTotals are the calls of coding agents in a period and what their context
// was made of.
type LedgerTotals struct {
	LedgerCoverage
	GroupBy string            `json:"group_by"`
	Data    []LedgerTotalsRow `json:"data"`
}

// @Summary Get what coding agents' context was made of
// @Description Tokens and cost of a period by agent type, category of content or tool, those that cost most first, from the context ledger (Enterprise). Days are UTC days. Only covered_calls of the calls are in the usage: what the context of the others was made of is not known. Amounts of different currencies must not be added up.
// @Tags Analytics
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param group_by query string true "agent_type, category or tool"
// @Param agent_type_id query string false "Only this agent type of the catalog"
// @Param app_id query int false "Only this App"
// @Param project_id query int false "Only this project; 0 for calls without one"
// @Param team_id query int false "Only this team; 0 for calls without one"
// @Param user_id query int false "Only this Studio user; 0 for calls without a known user"
// @Success 200 {object} LedgerTotals
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/ledger [get]
// @Security BearerAuth
func (a *API) getLedgerTotals(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	by := ledger.TotalsGroup(c.Query("group_by"))
	if !by.Valid() {
		analyticsBadRequest(c, "group_by must be agent_type, category or tool")
		return
	}
	f, ok := totalsFilter(c)
	if !ok {
		return
	}
	ctx, db := c.Request.Context(), a.service.DB
	totals, err := ledger.ReadTotals(ctx, db, f, by)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	names, err := ledger.CategoryNames(ctx, db, 0)
	if err != nil {
		ledgerReadError(c, err)
		return
	}
	out := LedgerTotals{LedgerCoverage: LedgerCoverage{totals.Calls, totals.CoveredCalls}, GroupBy: string(by), Data: []LedgerTotalsRow{}}
	for _, r := range totals.Rows {
		row := LedgerTotalsRow{Usage: []LedgerAmounts{}}
		switch by {
		case ledger.ByAgentType:
			row.Key, row.Name = r.AgentType, r.AgentType
			row.Coverage = &LedgerCoverage{r.Calls, r.CoveredCalls}
		case ledger.ByCategory:
			row.Key, row.Name = names[r.CategoryID].Key, names[r.CategoryID].Name
		default:
			row.Key, row.Name = r.Tool, r.Tool
		}
		for _, u := range r.Amounts {
			row.Usage = append(row.Usage, ledgerAmounts(u.Currency, u.LedgerAmounts))
		}
		out.Data = append(out.Data, row)
	}
	c.JSON(http.StatusOK, out)
}

// totalsFilter reads the period and the filters of the query.
func totalsFilter(c *gin.Context) (f ledger.TotalsFilter, ok bool) {
	var err error
	if f.From, f.To, err = getDateRange(c); err != nil {
		analyticsBadRequest(c, err.Error())
		return f, false
	}
	if f.AgentType, ok = agentTypeQuery(c); !ok {
		return f, false
	}
	for name, id := range map[string]**uint{"app_id": &f.AppID, "project_id": &f.ProjectID, "team_id": &f.TeamID, "user_id": &f.UserID} {
		if *id, ok = optionalUintQuery(c, name); !ok {
			return f, false
		}
	}
	return f, true
}
