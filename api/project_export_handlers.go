package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// maxProjectExportWindow bounds a project export (one year, leap day
// included), as team costs are bounded.
const maxProjectExportWindow = 366 * 24 * time.Hour

// readableProjects returns the projects the caller may export: those in the
// Workspaces where they hold projects:read, and those they are a Lead or
// Coordinator of. all is true when they may read every project.
func (a *API) readableProjects(c *gin.Context) (ids []uint, all bool, err error) {
	switch a.workspaceCheckMode(c) {
	case workspaceOpen:
		return nil, true, nil
	case workspaceDeny:
		return nil, false, nil
	}
	{
		allWS, wsIDs := authz.WorkspacesWith(c, authz.Read("projects"))
		if allWS {
			return nil, true, nil
		}
		if len(wsIDs) > 0 {
			def, err := a.service.DefaultWorkspaceID()
			if err != nil {
				return nil, false, err
			}
			q := a.service.DB.Model(&models.Project{})
			if slices.Contains(wsIDs, def) {
				q = q.Where("workspace_id IN ? OR workspace_id = 0", wsIDs)
			} else {
				q = q.Where("workspace_id IN ?", wsIDs)
			}
			if err := q.Pluck("id", &ids).Error; err != nil {
				return nil, false, err
			}
		}
	}
	// Project roles (Lead, Coordinator) reach their own projects whatever
	// the caller's role bindings say.
	if uid := currentUserID(c); uid != 0 {
		var roleIDs []uint
		if err := a.service.DB.Model(&models.ProjectRole{}).
			Joins("JOIN projects ON projects.id = project_roles.project_id AND projects.deleted_at IS NULL").
			Where("project_roles.user_id = ?", uid).
			Scopes(models.ProjectRoleInForce).
			Pluck("project_roles.project_id", &roleIDs).Error; err != nil {
			return nil, false, err
		}
		for _, id := range roleIDs {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids, false, nil
}

// projectExportFilter reads an export's range (start_date, end_date: dates,
// the end inclusive; default the 30 days up to end_date, else up to today;
// at most 366 days) and
// optional project_id, and resolves the projects the caller may export. It
// writes the response and returns false when refused.
func (a *API) projectExportFilter(c *gin.Context) (analytics.ProjectExportFilter, bool) {
	var f analytics.ProjectExportFilter
	if !a.service.ProjectsService().Enabled() {
		writeProjectError(c, projects.ErrEnterpriseFeature)
		return f, false
	}
	start, end, ok := projectRangeDates(c)
	if !ok {
		return f, false
	}
	f.Start, f.End = start, end

	ids, all, err := a.readableProjects(c)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return f, false
	}
	if !all && len(ids) == 0 {
		c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(authz.Read("projects")))
		return f, false
	}
	if !all {
		f.ProjectIDs = ids
	}
	if c.Query("project_id") != "" {
		pid, ok := parseUintQuery(c, "project_id")
		if !ok {
			return f, false
		}
		// A project the caller cannot read answers as a missing one.
		if !all && !slices.Contains(ids, pid) {
			helpers.SendErrorResponse(c, helpers.NewNotFoundError("project not found"))
			return f, false
		}
		f.ProjectIDs = []uint{pid}
	}
	return f, true
}

// projectRangeDates reads a project report's range: start_date and
// end_date (dates, the end inclusive), by default the 30 days up to
// end_date, else up to today; at most 366 days. It writes the response and
// returns false when refused.
func projectRangeDates(c *gin.Context) (start, end time.Time, ok bool) {
	now := time.Now().UTC()
	end = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	start = end.AddDate(0, 0, -30)
	if s := c.Query("end_date"); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			helpers.SendErrorResponse(c, helpers.NewBadRequestError("end_date must be YYYY-MM-DD"))
			return start, end, false
		}
		end = t.AddDate(0, 0, 1)
		start = end.AddDate(0, 0, -30)
	}
	if s := c.Query("start_date"); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			helpers.SendErrorResponse(c, helpers.NewBadRequestError("start_date must be YYYY-MM-DD"))
			return start, end, false
		}
		start = t
	}
	if !end.After(start) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("end_date must not be before start_date"))
		return start, end, false
	}
	if end.Sub(start) > maxProjectExportWindow {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("the date range may cover at most 366 days"))
		return start, end, false
	}
	return start, end, true
}

// parseUintQuery reads a positive integer query parameter, answering 400.
func parseUintQuery(c *gin.Context, name string) (uint, bool) {
	var v uint
	if _, err := fmt.Sscanf(c.Query(name), "%d", &v); err != nil || v == 0 || fmt.Sprint(v) != c.Query(name) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(name+" must be a positive integer"))
		return 0, false
	}
	return v, true
}

// startCSV sets the headers of a CSV download named after kind and range.
func startCSV(c *gin.Context, kind string, f analytics.ProjectExportFilter) {
	name := fmt.Sprintf("%s_%s_%s.csv", kind, f.Start.Format("20060102"), f.End.AddDate(0, 0, -1).Format("20060102"))
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusOK)
}

// @Summary Chargeback export per budget code
// @Description Spend charged to projects per period and budget code (optionally per member), with a currency column, as CSV; costs have 8 decimals. The budget code is each record's own (a renamed code keeps its old rows). Range at most 366 days, default the 30 days up to end_date (else today). Projects the caller may read: projects:read in their Workspace, or a Lead/Coordinator role on the project (Enterprise).
// @Tags Analytics
// @Produce text/csv
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Param period query string false "month (default), week (ISO, Monday) or day"
// @Param by query string false "member: one row per member as well"
// @Param project_id query int false "Only this project"
// @Success 200 {string} string "CSV"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /analytics/projects/export/chargeback [get]
// @Security BearerAuth
func (a *API) exportProjectChargeback(c *gin.Context) {
	period := c.DefaultQuery("period", analytics.PeriodMonth)
	if !analytics.ValidChargebackPeriod(period) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("period must be month, week or day"))
		return
	}
	by := c.Query("by")
	if by != "" && by != "member" {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("by must be member"))
		return
	}
	f, ok := a.projectExportFilter(c)
	if !ok {
		return
	}
	startCSV(c, "chargeback", f)
	if err := analytics.WriteChargeback(c.Request.Context(), a.service.DB, f, period, by == "member", c.Writer); err != nil {
		// The status is sent; the truncated download is the signal.
		slog.Error("chargeback export failed", "error", err)
	}
}

// @Summary Spend record export for projects
// @Description One CSV row per spend record charged to a project: record id, request id (as on the proxy logs), time, budget code (as recorded), project, member, App, LLM, model, tokens, cost (8 decimals), currency, interaction (api or chat) and source (studio or edge). Streamed; range at most 366 days, default the 30 days up to end_date (else today). Same access as the chargeback export (Enterprise).
// @Tags Analytics
// @Produce text/csv
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Param project_id query int false "Only this project"
// @Success 200 {string} string "CSV"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /analytics/projects/export/records [get]
// @Security BearerAuth
func (a *API) exportProjectRecords(c *gin.Context) {
	f, ok := a.projectExportFilter(c)
	if !ok {
		return
	}
	startCSV(c, "project_spend_records", f)
	if err := analytics.WriteProjectRecords(c.Request.Context(), a.service.DB, f, c.Writer); err != nil {
		slog.Error("project records export failed", "error", err)
	}
}
