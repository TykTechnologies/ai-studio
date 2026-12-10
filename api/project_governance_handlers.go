package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// Governance reads (DESIGN section 13). Each handler resolves what the
// caller may read into the projects.Range scope: projects:read in their
// Workspaces, or a Lead/Coordinator role on the project (their projects
// only). A project or user outside it answers 404, as a missing one.

// OrgOverviewBody is the organisation overview.
type OrgOverviewBody struct {
	Data projects.OrgOverview `json:"data"`
}

// ProjectOverviewBody is a project's Overview tab.
type ProjectOverviewBody struct {
	Data projects.ProjectOverview `json:"data"`
}

// MemberUsageBody is a member's drill-down in a project.
type MemberUsageBody struct {
	Data projects.MemberUsage `json:"data"`
}

// UserProjectsBody is a user's spend per project and outside projects.
type UserProjectsBody struct {
	Data projects.UserProjects `json:"data"`
}

// governanceEnabled answers 402 in Community Edition.
func (a *API) governanceEnabled(c *gin.Context) bool {
	if !a.service.ProjectsService().Enabled() {
		writeProjectError(c, projects.ErrEnterpriseFeature)
		return false
	}
	return true
}

func governanceInternalError(c *gin.Context) {
	simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
}

// readableScope is the caller's readable projects as a Range scope,
// narrowed to one Workspace by ?workspace_id= (the Default Workspace's
// projects may store 0).
func (a *API) readableScope(c *gin.Context) (projects.Range, bool) {
	var r projects.Range
	start, end, ok := projectRangeDates(c)
	if !ok {
		return r, false
	}
	r.Start, r.End = start, end
	ids, all, err := a.readableProjects(c)
	if err != nil {
		governanceInternalError(c)
		return r, false
	}
	raw, present := c.GetQuery("workspace_id")
	if !present || raw == "" {
		r.AllProjects, r.ProjectIDs = all, ids
		if r.ProjectIDs == nil {
			r.ProjectIDs = []uint{}
		}
		return r, true
	}
	ws, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || ws == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "workspace_id must be a positive integer")
		return r, false
	}
	stored := []uint{uint(ws)}
	def, err := a.service.DefaultWorkspaceID()
	if err != nil {
		governanceInternalError(c)
		return r, false
	}
	if uint(ws) == def {
		stored = append(stored, 0)
	}
	var inWS []uint
	if err := a.service.DB.WithContext(c.Request.Context()).Model(&models.Project{}).
		Where("workspace_id IN ?", stored).Pluck("id", &inWS).Error; err != nil {
		governanceInternalError(c)
		return r, false
	}
	r.ProjectIDs = []uint{}
	for _, id := range inWS {
		if all || slices.Contains(ids, id) {
			r.ProjectIDs = append(r.ProjectIDs, id)
		}
	}
	return r, true
}

// @Summary Organisation overview of projects
// @Description Spend in projects against unattributed spend for the range, the number of projects over budget and blocking, and one row per project the caller may read: budget code, Workspace, the range's spend (by currency), tokens and requests with a daily series, and the current budget period (spend from the enforcement tracker, ceiling, forecast after 48 hours of the period, allocated, flags) with active and total members. Unattributed and total spend are shown only to callers who read every project (then in_projects + unattributed = total); otherwise null. Range at most 366 days, default the 30 days up to end_date (else today). Projects read, or a Lead/Coordinator role (their projects only). Enterprise.
// @Tags Analytics
// @Produce json
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Param workspace_id query int false "Only the projects of this Workspace"
// @Success 200 {object} OrgOverviewBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /analytics/projects/overview [get]
// @Security BearerAuth
func (a *API) getProjectsOverview(c *gin.Context) {
	if !a.governanceEnabled(c) {
		return
	}
	r, ok := a.readableScope(c)
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().Overview(c.Request.Context(), actingUser(c), r)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, OrgOverviewBody{Data: *out})
}

// projectRange is the range of a one-project read, scoped to the project
// in the path once the caller may read it (loadProjectFor: 404 outside
// their Workspaces, unless they hold a role on it).
func (a *API) projectRange(c *gin.Context) (*models.Project, projects.Range, bool) {
	var r projects.Range
	if !a.governanceEnabled(c) {
		return nil, r, false
	}
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return nil, r, false
	}
	start, end, ok := projectRangeDates(c)
	if !ok {
		return nil, r, false
	}
	return p, projects.Range{Start: start, End: end, ProjectIDs: []uint{p.ID}}, true
}

// @Summary A project's Overview
// @Description The project's budget report and period tiles (spend from the enforcement tracker, forecast after 48 hours of the period, allocated, flags), active and total members, cost per active member, and for the range: spend (API and chat), token mix and requests, the daily series also stacked by model and by member (top 5, then other), the members table (allocation, period spend and use, range figures, share of the project's spend), spend by model and LLM, and the access snapshot (assets with privacy score, members holding them, since when). Range at most 366 days, default the 30 days up to end_date (else today). Projects read, or a Lead/Coordinator role on the project. Enterprise.
// @Tags Analytics
// @Produce json
// @Param id path int true "Project ID"
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Success 200 {object} ProjectOverviewBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /analytics/projects/{id}/overview [get]
// @Security BearerAuth
func (a *API) getProjectOverview(c *gin.Context) {
	p, r, ok := a.projectRange(c)
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().ProjectOverview(c.Request.Context(), actingUser(c), p.ID, r)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectOverviewBody{Data: *out})
}

// @Summary A member's usage in a project
// @Description One member's figures in the project (their member App's): allocation and this period's spend and use, and for the range spend, tokens and requests, a daily series and the models used. Any membership status (a removed member keeps their history); a user who was never a member answers 404. Range at most 366 days, default the 30 days up to end_date (else today). Projects read, or a Lead/Coordinator role on the project. Enterprise.
// @Tags Analytics
// @Produce json
// @Param id path int true "Project ID"
// @Param user_id path int true "User ID"
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Success 200 {object} MemberUsageBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /analytics/projects/{id}/members/{user_id} [get]
// @Security BearerAuth
func (a *API) getProjectMemberUsage(c *gin.Context) {
	p, r, ok := a.projectRange(c)
	if !ok {
		return
	}
	userID, ok := parseUintParam(c, "user_id")
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().MemberUsage(c.Request.Context(), actingUser(c), p.ID, userID, r)
	if errors.Is(err, projects.ErrNotFound) {
		simpleError(c, http.StatusNotFound, "Not Found", "Project member not found")
		return
	}
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, MemberUsageBody{Data: *out})
}

// @Summary A user's spend across projects
// @Description The user's figures (their member App's) in each project the caller may read where they are or were a member, for the range; their spend outside projects (own Apps and chat) only for callers who read every project (null otherwise). A user with no membership the caller may read answers 404. Range at most 366 days, default the 30 days up to end_date (else today). Projects read, or a Lead/Coordinator role (their projects only). Enterprise.
// @Tags Analytics
// @Produce json
// @Param id path int true "User ID"
// @Param start_date query string false "Start date (YYYY-MM-DD)"
// @Param end_date query string false "End date (YYYY-MM-DD, inclusive)"
// @Success 200 {object} UserProjectsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /analytics/users/{id}/projects [get]
// @Security BearerAuth
func (a *API) getUserProjects(c *gin.Context) {
	if !a.governanceEnabled(c) {
		return
	}
	userID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	r, ok := a.readableScope(c)
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().UserProjects(c.Request.Context(), actingUser(c), userID, r)
	if errors.Is(err, projects.ErrNotFound) {
		simpleError(c, http.StatusNotFound, "Not Found", "User not found")
		return
	}
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, UserProjectsBody{Data: *out})
}

// registerProjectGovernanceRoutes adds the governance reads. They are also
// open to Project Leads and Coordinators: the handlers limit them to their
// own projects (loadProjectFor, readableProjects).
func (a *API) registerProjectGovernanceRoutes(v1 *permRouter) {
	ws := v1.InWorkspace().ProjectRole(authz.ProjectCoordinator)
	ws.GET("/analytics/projects/overview", authz.Read("projects"), a.getProjectsOverview)
	ws.GET("/analytics/projects/:id/overview", authz.Read("projects"), a.getProjectOverview)
	ws.GET("/analytics/projects/:id/members/:user_id", authz.Read("projects"), a.getProjectMemberUsage)
	ws.GET("/analytics/users/:id/projects", authz.Read("projects"), a.getUserProjects)
}
