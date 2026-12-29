package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// BudgetSettings are the settings of one budget beside its amount and period.
type BudgetSettings struct {
	// AlertThresholds are the percentages of the budget at which alerts are
	// sent; empty means the default ones.
	AlertThresholds []int `json:"alert_thresholds"`
	// DefaultAlertThresholds are the percentages used without a setting.
	DefaultAlertThresholds []int `json:"default_alert_thresholds"`
	// Applied says whether this installation uses the settings of this kind
	// of budget. When false they are only stored.
	Applied bool `json:"applied"`
}

// BudgetSettingsBody is the settings of one budget.
type BudgetSettingsBody struct {
	Data BudgetSettings `json:"data"`
}

// BudgetSettingsPatch changes the settings it has; the others stay.
type BudgetSettingsPatch struct {
	// AlertThresholds are up to 10 different whole percentages from 1 to 100.
	// An empty list returns to the default.
	AlertThresholds *[]int `json:"alert_thresholds"`
}

// budgetSettingsLicensed answers 402 in the Community Edition.
func budgetSettingsLicensed(c *gin.Context) bool {
	if budget.IsEnterpriseAvailable() {
		return true
	}
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Budget settings are an Enterprise feature"))
	return false
}

func (a *API) writeBudgetSettings(c *gin.Context, scope models.BudgetScope, b models.BudgetBehaviour, err error) {
	switch {
	case errors.Is(err, services.ErrInvalidBudgetBehaviour):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case err != nil:
		logger.Errorf("budget settings: %s: %v", c.FullPath(), err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the budget settings")
	default:
		thresholds := b.Thresholds
		if thresholds == nil {
			thresholds = []int{}
		}
		c.JSON(http.StatusOK, BudgetSettingsBody{Data: BudgetSettings{
			AlertThresholds: thresholds, DefaultAlertThresholds: budget.DefaultAlertThresholds(), Applied: a.service.AppliesBudgetBehaviour(scope),
		}})
	}
}

// showBudgetSettings answers a GET for the budget of (scope, id).
func (a *API) showBudgetSettings(c *gin.Context, scope models.BudgetScope, id uint) {
	b, err := a.service.GetBudgetBehaviour(c.Request.Context(), scope, id)
	a.writeBudgetSettings(c, scope, b, err)
}

// patchBudgetSettings answers a PATCH for the budget of (scope, id).
func (a *API) patchBudgetSettings(c *gin.Context, scope models.BudgetScope, id uint) {
	var in BudgetSettingsPatch
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	d.DisallowUnknownFields() // a setting that is not known here must not seem to be saved
	if err := d.Decode(&in); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	b, err := a.service.UpdateBudgetBehaviour(c.Request.Context(), scope, id, func(b *models.BudgetBehaviour) {
		if in.AlertThresholds != nil {
			b.Thresholds = *in.AlertThresholds
		}
	})
	a.writeBudgetSettings(c, scope, b, err)
}

// budgetObject returns the :id of the path once the object exists.
func (a *API) budgetObject(c *gin.Context, model any) (uint, bool) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return 0, false
	}
	var n int64
	if err := a.service.DB.WithContext(c.Request.Context()).Model(model).Where("id = ?", id).Count(&n).Error; err != nil {
		a.writeBudgetSettings(c, "", models.BudgetBehaviour{}, err)
		return 0, false
	}
	if n == 0 {
		simpleError(c, http.StatusNotFound, "Not Found", "no such object")
		return 0, false
	}
	return id, true
}

// @Summary Get the settings of a budget
// @Description At which percentages of the budget of an App, LLM provider or team alerts are sent. Needs read access to the object. Enterprise.
// @Tags budget-settings
// @Produce json
// @Param id path int true "App, LLM or team ID"
// @Success 200 {object} BudgetSettingsBody
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /apps/{id}/budget-settings [get]
// @Router /llms/{id}/budget-settings [get]
// @Router /groups/{id}/budget-settings [get]
// @Security BearerAuth
func (a *API) getBudgetSettings(scope models.BudgetScope, model any) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !budgetSettingsLicensed(c) {
			return
		}
		if id, ok := a.budgetObject(c, model); ok {
			a.showBudgetSettings(c, scope, id)
		}
	}
}

// @Summary Change the settings of a budget
// @Description Changes the settings sent; omitted ones stay. Needs the permission that the budget itself needs: apps, llms or groups write. The App of a project member answers 409: use the member's budget settings. Enterprise.
// @Tags budget-settings
// @Accept json
// @Produce json
// @Param id path int true "App, LLM or team ID"
// @Param body body BudgetSettingsPatch true "Settings"
// @Success 200 {object} BudgetSettingsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/budget-settings [patch]
// @Router /llms/{id}/budget-settings [patch]
// @Router /groups/{id}/budget-settings [patch]
// @Security BearerAuth
func (a *API) updateBudgetSettings(scope models.BudgetScope, model any) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !budgetSettingsLicensed(c) {
			return
		}
		id, ok := a.budgetObject(c, model)
		if !ok {
			return
		}
		if scope == models.BudgetScopeApp {
			app, err := a.service.GetAppByID(id)
			if err != nil {
				a.writeBudgetSettings(c, scope, models.BudgetBehaviour{}, err)
				return
			}
			if app.ManagedByProject {
				writeProjectRefusal(c, projects.ErrManagedByProject.WithMessage(
					"this App is managed by its project: change the budget settings of the project member instead"))
				return
			}
		}
		a.patchBudgetSettings(c, scope, id)
	}
}

// @Summary Get the settings of a project's budget
// @Description At which percentages of the project's ceiling alerts are sent. Projects read, or a Lead or Coordinator role on the project. Enterprise.
// @Tags budget-settings
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} BudgetSettingsBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/budget-settings [get]
// @Security BearerAuth
func (a *API) getProjectBudgetSettings(c *gin.Context) {
	if p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator); ok {
		a.showBudgetSettings(c, models.BudgetScopeProject, p.ID)
	}
}

// @Summary Change the settings of a project's budget
// @Description Changes the settings sent; omitted ones stay. Needs projects write, as the ceiling does. Enterprise.
// @Tags budget-settings
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body BudgetSettingsPatch true "Settings"
// @Success 200 {object} BudgetSettingsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/budget-settings [patch]
// @Security BearerAuth
func (a *API) updateProjectBudgetSettings(c *gin.Context) {
	if p, ok := a.loadVisibleProject(c, authz.Write("projects")); ok {
		a.patchBudgetSettings(c, models.BudgetScopeProject, p.ID)
	}
}

// projectMemberBudget returns the membership in the path, of a user
// (:user_id) or an agent (:app_id), whatever its status.
func (a *API) projectMemberBudget(c *gin.Context, projectID uint) (uint, bool) {
	kind, param := models.ProjectMemberKindUser, "user_id"
	if c.Param(param) == "" {
		kind, param = models.ProjectMemberKindAgent, "app_id"
	}
	id, ok := parseUintParam(c, param)
	if !ok {
		return 0, false
	}
	var ids []uint
	err := a.service.DB.WithContext(c.Request.Context()).Model(&models.ProjectMember{}).
		Where("project_id = ? AND kind = ? AND "+param+" = ?", projectID, kind, id).Pluck("id", &ids).Error
	if err != nil {
		writeProjectError(c, err)
		return 0, false
	}
	if len(ids) == 0 {
		simpleError(c, http.StatusNotFound, "Not Found", "not a member of this project")
		return 0, false
	}
	return ids[0], true
}

// @Summary Get the settings of a project member's budget
// @Description At which percentages of the member's allocation alerts are sent. Projects read, or a Lead or Coordinator role on the project. Enterprise.
// @Tags budget-settings
// @Produce json
// @Param id path int true "Project ID"
// @Param user_id path int true "User ID"
// @Success 200 {object} BudgetSettingsBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/{user_id}/budget-settings [get]
// @Security BearerAuth
func (a *API) getProjectMemberBudgetSettings(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	if id, ok := a.projectMemberBudget(c, p.ID); ok {
		a.showBudgetSettings(c, models.BudgetScopeProjectMember, id)
	}
}

// @Summary Change the settings of a project member's budget
// @Description Changes the settings sent; omitted ones stay. Needs projects write or a Lead role on the project, as the member's allocation does. Enterprise.
// @Tags budget-settings
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param user_id path int true "User ID"
// @Param body body BudgetSettingsPatch true "Settings"
// @Success 200 {object} BudgetSettingsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/{user_id}/budget-settings [patch]
// @Security BearerAuth
func (a *API) updateProjectMemberBudgetSettings(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectLead)
	if !ok {
		return
	}
	if id, ok := a.projectMemberBudget(c, p.ID); ok {
		a.patchBudgetSettings(c, models.BudgetScopeProjectMember, id)
	}
}

// @Summary Get the settings of an agent member's budget
// @Description As GET /projects/{id}/members/{user_id}/budget-settings, for an agent. Enterprise.
// @Tags budget-settings
// @Produce json
// @Param id path int true "Project ID"
// @Param app_id path int true "Agent App ID"
// @Success 200 {object} BudgetSettingsBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/agents/{app_id}/budget-settings [get]
// @Security BearerAuth
func (a *API) getProjectAgentMemberBudgetSettings(c *gin.Context) {
	a.getProjectMemberBudgetSettings(c)
}

// @Summary Change the settings of an agent member's budget
// @Description As PATCH /projects/{id}/members/{user_id}/budget-settings, for an agent. Enterprise.
// @Tags budget-settings
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param app_id path int true "Agent App ID"
// @Param body body BudgetSettingsPatch true "Settings"
// @Success 200 {object} BudgetSettingsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/agents/{app_id}/budget-settings [patch]
// @Security BearerAuth
func (a *API) updateProjectAgentMemberBudgetSettings(c *gin.Context) {
	a.updateProjectMemberBudgetSettings(c)
}

// identityBudgetParam returns the id of the budget in the path.
func (a *API) identityBudgetParam(c *gin.Context) (uint, bool) {
	id, err := a.service.IdentityBudgetID(c.Request.Context(), c.Param("scope"), strings.TrimPrefix(c.Param("key"), "/"))
	if err != nil {
		identityBudgetError(c, err)
		return 0, false
	}
	return id, true
}

// @Summary Get the settings of a user's or agent type's budget
// @Description At which percentages of the budget alerts are sent. A user's budget needs users:read, an agent type's agent-types:read. Enterprise.
// @Tags budget-settings
// @Produce json
// @Param scope path string true "user or agent_type"
// @Param key path string true "User id or agent type id"
// @Success 200 {object} BudgetSettingsBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /identity-budget-settings/{scope}/{key} [get]
// @Security BearerAuth
func (a *API) getIdentityBudgetSettings(c *gin.Context) {
	if !budgetSettingsLicensed(c) {
		return
	}
	if id, ok := a.identityBudgetParam(c); ok {
		a.showBudgetSettings(c, models.BudgetScopeIdentity, id)
	}
}

// @Summary Change the settings of a user's or agent type's budget
// @Description Changes the settings sent; omitted ones stay. Needs what the budget itself needs: users:write, and a full administrator when the user is one, or agent-types:write. Enterprise.
// @Tags budget-settings
// @Accept json
// @Produce json
// @Param scope path string true "user or agent_type"
// @Param key path string true "User id or agent type id"
// @Param body body BudgetSettingsPatch true "Settings"
// @Success 200 {object} BudgetSettingsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /identity-budget-settings/{scope}/{key} [patch]
// @Security BearerAuth
func (a *API) updateIdentityBudgetSettings(c *gin.Context) {
	if !budgetSettingsLicensed(c) || !a.mayBudgetIdentity(c) {
		return
	}
	if id, ok := a.identityBudgetParam(c); ok {
		a.patchBudgetSettings(c, models.BudgetScopeIdentity, id)
	}
}

// registerBudgetSettingsRoutes adds the settings of every kind of budget,
// each with the permission of the budget itself.
func (a *API) registerBudgetSettingsRoutes(v1 *permRouter) {
	ws := v1.InWorkspace()
	readApps, writeApps := authz.Read("apps"), authz.Write("apps")
	ws.GET("/apps/:id/budget-settings", readApps, a.onObject(&models.App{}, readApps, appNotFound), a.getBudgetSettings(models.BudgetScopeApp, &models.App{}))
	ws.PATCH("/apps/:id/budget-settings", writeApps, a.onObject(&models.App{}, writeApps, appNotFound), a.updateBudgetSettings(models.BudgetScopeApp, &models.App{}))
	readLLMs, writeLLMs := authz.Read("llms"), authz.Write("llms")
	ws.GET("/llms/:id/budget-settings", readLLMs, a.onObject(&models.LLM{}, readLLMs), a.getBudgetSettings(models.BudgetScopeLLM, &models.LLM{}))
	ws.PATCH("/llms/:id/budget-settings", writeLLMs, a.onObject(&models.LLM{}, writeLLMs), a.updateBudgetSettings(models.BudgetScopeLLM, &models.LLM{}))
	v1.GET("/groups/:id/budget-settings", authz.Read("groups"), a.getBudgetSettings(models.BudgetScopeTeam, &models.Group{}))
	v1.PATCH("/groups/:id/budget-settings", authz.Write("groups"), a.updateBudgetSettings(models.BudgetScopeTeam, &models.Group{}))

	coordinator, lead := ws.ProjectRole(authz.ProjectCoordinator), ws.ProjectRole(authz.ProjectLead)
	coordinator.GET("/projects/:id/budget-settings", authz.Read("projects"), a.getProjectBudgetSettings)
	ws.PATCH("/projects/:id/budget-settings", authz.Write("projects"), a.updateProjectBudgetSettings)
	coordinator.GET("/projects/:id/members/:user_id/budget-settings", authz.Read("projects"), a.getProjectMemberBudgetSettings)
	lead.PATCH("/projects/:id/members/:user_id/budget-settings", authz.Write("projects"), a.updateProjectMemberBudgetSettings)
	coordinator.GET("/projects/:id/members/agents/:app_id/budget-settings", authz.Read("projects"), a.getProjectAgentMemberBudgetSettings)
	lead.PATCH("/projects/:id/members/agents/:app_id/budget-settings", authz.Write("projects"), a.updateProjectAgentMemberBudgetSettings)

	// The key is the rest of the path, as in /identity-budgets.
	v1.HandleFn("GET", "/identity-budget-settings/:scope/*key", func(c *gin.Context) authz.Permission {
		return authz.Read(identityBudgetResource(c.Param("scope")))
	}, a.getIdentityBudgetSettings)
	v1.HandleFn("PATCH", "/identity-budget-settings/:scope/*key", writeIdentityBudget, a.updateIdentityBudgetSettings)
}
