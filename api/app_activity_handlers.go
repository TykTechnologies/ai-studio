package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// maxActivityApps caps the app_ids of one /analytics/app-activity call: a
// page of the Agents list, with room to spare.
const maxActivityApps = 500

// lastSeenDays is how far back "last seen" looks, as on the agent detail
// page (LAST_SEEN_DAYS in agentIdentityService.js).
const lastSeenDays = 90

// lastSeenSince is the start of the last-seen window: midnight UTC
// lastSeenDays ago, the start date the agent detail page asks for.
func lastSeenSince(now time.Time) time.Time {
	day := now.UTC().AddDate(0, 0, -lastSeenDays)
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
}

// AppActivityRow is one App's spend this budget period, its allocation and
// when it was last seen.
type AppActivityRow struct {
	AppID              uint               `json:"app_id"`
	CurrentUsage       float64            `json:"current_usage"`
	MonthlyBudget      *float64           `json:"monthly_budget"`
	Percentage         *float64           `json:"percentage"`
	StartDate          time.Time          `json:"start_date"`
	Currency           string             `json:"currency,omitempty"`
	MixedCurrencySpend map[string]float64 `json:"mixed_currency_spend,omitempty"`
	// LastSeen is the time of the App's newest proxy log (LLM calls) or MCP
	// call through a Tyk Gateway in the last 90 days; null when there is
	// none or the caller may not read proxy logs. Calls to AI Studio's
	// tools and data sources do not count.
	LastSeen *time.Time `json:"last_seen"`
}

// AppActivityResponse is the answer of /analytics/app-activity.
type AppActivityResponse struct {
	Data []AppActivityRow `json:"data"`
	// LastSeenShown is false when the caller may not read proxy logs: no
	// row then carries last_seen.
	LastSeenShown bool `json:"last_seen_shown"`
}

// parseAppIDs reads ?app_ids=1,2,3: positive integers, at most
// maxActivityApps, duplicates dropped.
func parseAppIDs(raw string) ([]uint, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxActivityApps {
		return nil, false
	}
	seen := make(map[uint]bool, len(parts))
	ids := make([]uint, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 32)
		if err != nil || n == 0 {
			return nil, false
		}
		if !seen[uint(n)] {
			seen[uint(n)] = true
			ids = append(ids, uint(n))
		}
	}
	return ids, true
}

// @Summary Spend, allocation and last seen of a page of Apps
// @Description The Agents list's per-row figures (TAS-118) in one call: each App's spend this budget period (as /analytics/budget-usage-for-app reports it), its allocation, and last_seen, the time of its newest proxy log (LLM calls, through AI Studio's own gateway or a Microgateway) or MCP call through a Tyk Gateway in the last 90 days; calls to AI Studio's tools and data sources do not count. Apps the caller may not see are left out; last_seen needs proxy-logs read.
// @Tags analytics
// @Produce json
// @Param app_ids query string true "Comma-separated App ids, at most 500"
// @Success 200 {object} AppActivityResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /analytics/app-activity [get]
// @Security BearerAuth
func (a *API) getAppActivity(c *gin.Context) {
	ids, ok := parseAppIDs(c.Query("app_ids"))
	if !ok {
		jsonError(c, http.StatusBadRequest, "Bad Request", "app_ids must be up to 500 comma-separated positive App ids")
		return
	}

	// Only the Apps the caller may see, as the Apps list scopes them: one
	// they may not see is left out, as if it did not exist.
	var apps []models.App
	if err := a.service.DB.WithContext(c.Request.Context()).Scopes(a.workspaceListScope(c, "apps", "apps.workspace_id")).
		Where("apps.id IN ?", ids).Find(&apps).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to load the apps")
		return
	}

	// Spend this budget period, as the detail page reads it
	// (getBudgetUsageForApp): spend is tracked in Enterprise only, and a
	// period that mixes currencies reports 0 and the spend by currency.
	now := time.Now()
	rows := make([]AppActivityRow, len(apps))
	windows := make([]analytics.AppSpendWindow, len(apps))
	visible := make([]uint, len(apps))
	for i, app := range apps {
		start, _ := budget.Period(budget.PeriodKind(app.BudgetPeriod), app.BudgetStartDate, now)
		rows[i] = AppActivityRow{AppID: app.ID, MonthlyBudget: app.MonthlyBudget, StartDate: start}
		windows[i] = analytics.AppSpendWindow{AppID: app.ID, Start: start}
		visible[i] = app.ID
	}
	if budget.IsEnterpriseAvailable() {
		spend, err := analytics.GetAppSpending(a.service.DB.WithContext(c.Request.Context()), windows, now)
		if err != nil {
			jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get spending")
			return
		}
		for i := range rows {
			rows[i].Currency, rows[i].CurrentUsage, rows[i].MixedCurrencySpend = budget.SplitCurrency(spend[rows[i].AppID])
		}
	}
	for i := range rows {
		if b := rows[i].MonthlyBudget; b != nil && *b > 0 {
			p := rows[i].CurrentUsage / *b * 100
			rows[i].Percentage = &p
		}
	}

	// Last seen needs proxy-logs read, as the detail page's source does.
	resp := AppActivityResponse{Data: rows, LastSeenShown: authz.Can(c, authz.Read("proxy-logs"))}
	if resp.LastSeenShown {
		seen, err := analytics.GetAppsLastSeen(a.service.DB.WithContext(c.Request.Context()), visible, lastSeenSince(now))
		if err != nil {
			jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get last seen")
			return
		}
		for i := range rows {
			if t, ok := seen[rows[i].AppID]; ok {
				rows[i].LastSeen = &t
			}
		}
	}
	c.JSON(http.StatusOK, resp)
}
