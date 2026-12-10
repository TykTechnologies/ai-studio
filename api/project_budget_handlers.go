package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// ProjectBudgetBody is a project's budget report.
type ProjectBudgetBody struct {
	Data projects.BudgetReport `json:"data"`
}

// @Summary A project's budget
// @Description The project's ceiling, period and enforcement; spend this period (API and chat, by currency; the figure the ceiling check uses); the members' allocations (allocated, unallocated) with the flags over_budget, blocking (a hard-blocking project whose Apps are refused) and over_allocated (allowed, a warning); and one row per member (not removed) with their allocation and their member App's spend this period. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectBudgetBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/budget [get]
// @Security BearerAuth
func (a *API) getProjectBudget(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	r, err := a.service.ProjectsService().GetBudgetReport(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectBudgetBody{Data: *r})
}

// @Summary Reset a project's budget
// @Description Starts a new budget period now (budget_start_date becomes now): spend before it no longer counts against the ceiling, and a blocked project's Apps are served again. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectBudgetBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/budget/reset [post]
// @Security BearerAuth
func (a *API) resetProjectBudget(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	svc := a.service.ProjectsService()
	if err := svc.ResetBudget(c.Request.Context(), actingUser(c), p.ID); err != nil {
		writeProjectError(c, err)
		return
	}
	r, err := svc.GetBudgetReport(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectBudgetBody{Data: *r})
}

// registerProjectBudgetRoutes adds the project budget routes.
func (a *API) registerProjectBudgetRoutes(ws *permRouter) {
	// The report is also open to the project's Coordinators and Leads
	// (DESIGN section 10); the reset stays projects write.
	ws.ProjectRole(authz.ProjectCoordinator).GET("/projects/:id/budget", authz.Read("projects"), a.getProjectBudget)
	ws.POST("/projects/:id/budget/reset", authz.Write("projects"), a.resetProjectBudget)
}
