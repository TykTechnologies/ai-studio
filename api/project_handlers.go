package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Projects (Enterprise; Community Edition answers 402 on every route):
// billable budget codes with their own asset set and Leads and
// Coordinators. Projects are Workspace objects (workspace_full): hidden
// (404) outside the Workspaces the caller's projects read covers, written
// with projects write in their Workspace. A project never moves between
// Workspaces (409). See features/Projects.md.

// ProjectAttributes are a project's request attributes: the create input,
// and on PATCH the fields to change (an omitted one is left as it is).
type ProjectAttributes struct {
	projects.ProjectInput
	ExternalRefInput
}

// ProjectInputBody is the JSON:API body of POST and PATCH /projects and
// PUT /projects/by-external-id.
type ProjectInputBody struct {
	Data struct {
		Type       string            `json:"type"`
		Attributes ProjectAttributes `json:"attributes"`
	} `json:"data"`
}

// ProjectResponseAttributes are a project's response attributes.
type ProjectResponseAttributes struct {
	WorkspaceID             uint       `json:"workspace_id"`
	Name                    string     `json:"name"`
	BudgetCode              string     `json:"budget_code"`
	Description             string     `json:"description"`
	Status                  string     `json:"status"`
	MonthlyBudget           *float64   `json:"monthly_budget"`
	BudgetPeriod            string     `json:"budget_period"`
	BudgetStartDate         *time.Time `json:"budget_start_date"`
	Enforcement             string     `json:"enforcement"`
	DefaultMemberAllocation *float64   `json:"default_member_allocation"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
	ExternalRefAttributes
}

// ProjectResponse is one project as JSON:API data.
type ProjectResponse struct {
	Type       string                    `json:"type"`
	ID         string                    `json:"id"`
	Attributes ProjectResponseAttributes `json:"attributes"`
}

func serializeProject(p *models.Project) ProjectResponse {
	return ProjectResponse{
		Type: "projects",
		ID:   strconv.FormatUint(uint64(p.ID), 10),
		Attributes: ProjectResponseAttributes{
			WorkspaceID: p.WorkspaceID, Name: p.Name, BudgetCode: p.BudgetCode, Description: p.Description,
			Status: p.Status, MonthlyBudget: p.MonthlyBudget, BudgetPeriod: p.BudgetPeriod,
			BudgetStartDate: p.BudgetStartDate, Enforcement: p.Enforcement,
			DefaultMemberAllocation: p.DefaultMemberAllocation, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
			ExternalRefAttributes: externalRefAttributes(p.ExternalRef, p.UpdatedAt),
		},
	}
}

// ProjectAssetsBody is the body of GET and PUT /projects/{id}/assets.
type ProjectAssetsBody struct {
	Data []projects.Asset `json:"data"`
}

// ProjectRolesBody is the body of GET and PUT /projects/{id}/roles.
type ProjectRolesBody struct {
	Data []projects.RoleAssignment `json:"data"`
}

func projectNotFound(c *gin.Context) {
	simpleError(c, http.StatusNotFound, "Not Found", "Project not found")
}

// writeProjectRefusal answers a project refusal (a *projects.Error, or
// models.ErrManagedByProject: whatever projects.AsError recognises) with
// its status and code, and reports whether it did. It writes nothing for
// any other error (nil included), so a handler outside the projects API
// (Apps, chat) can fall back to its own error mapping.
func writeProjectRefusal(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	pe, ok := projects.AsError(err)
	if !ok {
		return false
	}
	c.JSON(pe.Status, authz.Body(http.StatusText(pe.Status), pe.Message, string(pe.Code)))
	c.Abort()
	return true
}

// writeProjectError answers any projects service error: a refusal
// (writeProjectRefusal), the service's sentinel errors, and 500 for the
// rest.
func writeProjectError(c *gin.Context, err error) {
	if writeProjectRefusal(c, err) {
		return
	}
	switch {
	case isQuotaExceeded(err):
		// A license limit (joining a project creates an App).
		ee, _ := entitlements.AsExceeded(err)
		helpers.SendErrorResponse(c, ee.HTTPError())
	case isWorkspaceNotFound(err):
		invalidWorkspace(c)
		return
	case errors.Is(err, projects.ErrNotFound):
		projectNotFound(c)
	case errors.Is(err, projects.ErrInviteNotFound):
		simpleError(c, http.StatusNotFound, "Not Found", "Project invite not found")
	case errors.Is(err, projects.ErrInviteClosed):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, projects.ErrValidation), errors.Is(err, models.ErrInvalidExternalID), errors.Is(err, models.ErrInvalidManagedBy):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, projects.ErrDuplicateBudgetCode), errors.Is(err, projects.ErrConflict),
		errors.Is(err, models.ErrExternalIDImmutable):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, projects.ErrForbidden):
		simpleError(c, http.StatusForbidden, "Forbidden", err.Error())
	case models.IsUniqueViolation(err):
		simpleError(c, http.StatusConflict, "Conflict", "another project has that external_id")
	default:
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
	c.Abort()
}

func actingUser(c *gin.Context) *models.User {
	u, _ := currentUser(c)
	return u
}

// projectChanged tells the other replicas to drop their cached project
// lookups.
func projectChanged(c *gin.Context) {
	replicas.Signal(c.Request.Context(), replicas.SignalProjects)
}

// bindProject binds a JSON:API project body (kept for re-binding).
func bindProject(c *gin.Context) (*ProjectAttributes, bool) {
	var body ProjectInputBody
	if err := c.ShouldBindBodyWith(&body, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return nil, false
	}
	attrs := &body.Data.Attributes
	ref := attrs.ExternalRefInput.Ref()
	if err := ref.Validate(); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	if ref.ExternalID != "" || ref.ManagedBy != "" {
		attrs.ProjectInput.ExternalRef = &ref
	}
	return attrs, true
}

// loadVisibleProject reads project :id and answers 404 when it is missing
// or hidden from the caller, then requires perm in its Workspace (403).
func (a *API) loadVisibleProject(c *gin.Context, perm authz.Permission) (*models.Project, bool) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return nil, false
	}
	p, err := a.service.ProjectsService().Get(c.Request.Context(), actingUser(c), id)
	if err != nil {
		writeProjectError(c, err)
		return nil, false
	}
	if !a.requireVisible(c, "projects", p.WorkspaceID, projectNotFound) {
		return nil, false
	}
	if perm.Action() != authz.ActionRead && !a.requireInWorkspace(c, perm, p.WorkspaceID) {
		return nil, false
	}
	return p, true
}

// projectListWorkspaces is the Workspace filter of a project list: nil for
// every Workspace, else the Workspaces the caller's read covers (0 with the
// Default, whose objects may store 0), narrowed by ?workspace_id=.
func (a *API) projectListWorkspaces(c *gin.Context) ([]uint, bool) {
	def, err := a.service.DefaultWorkspaceID()
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return nil, false
	}
	expand := func(ids []uint) []uint {
		out := append([]uint{}, ids...)
		for _, id := range ids {
			if id == def {
				out = append(out, 0)
				break
			}
		}
		return out
	}
	var scope []uint // nil: all
	switch a.workspaceCheckMode(c) {
	case workspaceDeny:
		scope = []uint{}
	case workspaceCheck:
		if all, ids := authz.WorkspacesWith(c, authz.Read("projects")); !all {
			scope = expand(ids)
		}
	}
	raw, present := c.GetQuery("workspace_id")
	if !present || raw == "" {
		return scope, true
	}
	id, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || id == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "workspace_id must be a positive integer")
		return nil, false
	}
	filter := expand([]uint{uint(id)})
	if scope == nil {
		return filter, true
	}
	allowed := map[uint]bool{}
	for _, w := range scope {
		allowed[w] = true
	}
	out := []uint{}
	for _, w := range filter {
		if allowed[w] {
			out = append(out, w)
		}
	}
	return out, true
}

// @Summary List projects
// @Description Projects in the Workspaces the caller can read, by name (Enterprise)
// @Tags projects
// @Produce json
// @Param status query string false "active or archived"
// @Param search query string false "Name or budget code contains"
// @Param workspace_id query int false "Workspace"
// @Param page query int false "Page (from 1)"
// @Param page_size query int false "Page size (max 500)"
// @Success 200 {object} map[string]interface{}
// @Failure 402 {object} ErrorResponse
// @Router /projects [get]
// @Security BearerAuth
func (a *API) listProjects(c *gin.Context) {
	ws, ok := a.projectListWorkspaces(c)
	if !ok {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	list, total, err := a.service.ProjectsService().List(c.Request.Context(), actingUser(c), projects.ListOptions{
		WorkspaceIDs: ws, Status: c.Query("status"), Search: c.Query("search"), Page: page, PageSize: size,
	})
	if err != nil {
		writeProjectError(c, err)
		return
	}
	out := make([]ProjectResponse, 0, len(list))
	for i := range list {
		out = append(out, serializeProject(&list[i]))
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": gin.H{"total_count": total, "page": page, "page_size": size}})
}

// @Summary Create a project
// @Description Creates a project in a Workspace (the landing rules of every Workspace object). budget_code is unique among live projects, any case (409). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param body body ProjectInputBody true "Project"
// @Success 201 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Router /projects [post]
// @Security BearerAuth
func (a *API) createProject(c *gin.Context) {
	if !a.service.ProjectsService().Enabled() {
		writeProjectError(c, projects.ErrEnterpriseFeature) // before the Workspace landing rule
		return
	}
	attrs, ok := bindProject(c)
	if !ok {
		return
	}
	ws, ok := a.resolveCreateWorkspace(c, "projects", attrs.WorkspaceID)
	if !ok {
		return
	}
	in := attrs.ProjectInput
	in.WorkspaceID = &ws
	p, err := a.service.ProjectsService().Create(c.Request.Context(), actingUser(c), in)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	setResourceVersionETag(c, p.UpdatedAt)
	c.JSON(http.StatusCreated, gin.H{"data": serializeProject(p)})
}

// @Summary Get a project
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} map[string]interface{}
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id} [get]
// @Security BearerAuth
func (a *API) getProject(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Read("projects"))
	if !ok {
		return
	}
	setResourceVersionETag(c, p.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": serializeProject(p)})
}

// @Summary Update a project
// @Description Changes the attributes sent; omitted ones stay. clear_monthly_budget and clear_default_member_allocation set those to none. A different workspace_id is refused (409). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectInputBody true "Changes"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id} [patch]
// @Security BearerAuth
func (a *API) updateProject(c *gin.Context) {
	stored, ok := a.loadVisibleProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	attrs, ok := bindProject(c)
	if !ok {
		return
	}
	p, err := a.service.ProjectsService().Update(c.Request.Context(), actingUser(c), stored.ID, attrs.ProjectInput)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	projectChanged(c)
	setResourceVersionETag(c, p.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": serializeProject(p)})
}

// @Summary Delete a project
// @Description Deletes a project with no spend history and no Apps (409 otherwise: archive it). Enterprise.
// @Tags projects
// @Param id path int true "Project ID"
// @Success 204
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id} [delete]
// @Security BearerAuth
func (a *API) deleteProject(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Delete("projects"))
	if !ok {
		return
	}
	if err := a.service.ProjectsService().Delete(c.Request.Context(), actingUser(c), p.ID); err != nil {
		writeProjectError(c, err)
		return
	}
	projectChanged(c)
	c.Status(http.StatusNoContent)
}

// setProjectArchived is POST /projects/{id}/archive and /unarchive.
func (a *API) setProjectArchived(archived bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		stored, ok := a.loadVisibleProject(c, authz.Write("projects"))
		if !ok {
			return
		}
		svc := a.service.ProjectsService()
		op := svc.Unarchive
		if archived {
			op = svc.Archive
		}
		p, err := op(c.Request.Context(), actingUser(c), stored.ID)
		if err != nil {
			writeProjectError(c, err)
			return
		}
		projectChanged(c)
		c.JSON(http.StatusOK, gin.H{"data": serializeProject(p)})
	}
}

// archiveProject godoc
// @Summary Archive a project
// @Description Requests charged to an archived project are refused; its history and reports stay. Idempotent. Enterprise.
// @Tags projects
// @Param id path int true "Project ID"
// @Success 200 {object} map[string]interface{}
// @Router /projects/{id}/archive [post]
// @Security BearerAuth
func (a *API) archiveProject(c *gin.Context) { a.setProjectArchived(true)(c) }

// unarchiveProject godoc
// @Summary Unarchive a project
// @Tags projects
// @Param id path int true "Project ID"
// @Success 200 {object} map[string]interface{}
// @Router /projects/{id}/unarchive [post]
// @Security BearerAuth
func (a *API) unarchiveProject(c *gin.Context) { a.setProjectArchived(false)(c) }

// @Summary Get a project's assets
// @Description The asset set every member App holds (type: llm, tool, datasource, mcp_server, model_router, semantic_router, plugin_resource with id plugin_id:slug:instance_id). Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectAssetsBody
// @Router /projects/{id}/assets [get]
// @Security BearerAuth
func (a *API) getProjectAssets(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Read("projects"))
	if !ok {
		return
	}
	assets, err := a.service.ProjectsService().GetAssets(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAssetsBody{Data: assets})
}

// @Summary Replace a project's assets
// @Description Replaces the asset set, validated as a whole with the App rules (existence, routers in the project's Workspace or the Default, privacy; a refusal names the asset). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectAssetsBody true "Assets"
// @Success 200 {object} ProjectAssetsBody
// @Failure 400 {object} ErrorResponse
// @Router /projects/{id}/assets [put]
// @Security BearerAuth
func (a *API) setProjectAssets(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	var body ProjectAssetsBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	assets, err := a.service.ProjectsService().SetAssets(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAssetsBody{Data: assets})
}

// @Summary Get a project's Leads and Coordinators
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectRolesBody
// @Router /projects/{id}/roles [get]
// @Security BearerAuth
func (a *API) getProjectRoles(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Read("projects"))
	if !ok {
		return
	}
	roles, err := a.service.ProjectsService().GetRoles(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectRolesBody{Data: roles})
}

// @Summary Replace a project's Leads and Coordinators
// @Description One role per user (lead or coordinator); service accounts are refused (409). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectRolesBody true "Roles"
// @Success 200 {object} ProjectRolesBody
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id}/roles [put]
// @Security BearerAuth
func (a *API) setProjectRoles(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	var body ProjectRolesBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	roles, err := a.service.ProjectsService().SetRoles(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	projectChanged(c)
	c.JSON(http.StatusOK, ProjectRolesBody{Data: roles})
}

// @Summary Get the project settings
// @Tags projects
// @Produce json
// @Success 200 {object} models.ProjectSettings
// @Failure 402 {object} ErrorResponse
// @Router /project-settings [get]
// @Security BearerAuth
func (a *API) getProjectSettings(c *gin.Context) {
	s, err := a.service.ProjectsService().GetSettings(c.Request.Context())
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

// @Summary Update the project settings
// @Description personal_keys_enabled and require_project (both default off). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param body body models.ProjectSettings true "Settings"
// @Success 200 {object} models.ProjectSettings
// @Failure 402 {object} ErrorResponse
// @Router /project-settings [put]
// @Security BearerAuth
func (a *API) updateProjectSettings(c *gin.Context) {
	var body models.ProjectSettings
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	s, err := a.service.ProjectsService().UpdateSettings(c.Request.Context(), actingUser(c), body)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	projectChanged(c)
	c.JSON(http.StatusOK, s)
}

// projectExternalIDRoutes are PUT and GET /projects/by-external-id: an
// idempotent apply of the full create input (Operator, Terraform).
func (a *API) projectExternalIDRoutes() externalIDRoutes[models.Project] {
	return externalIDRoutes[models.Project]{
		resource: "projects",
		kind:     services.ExternalKindProject,
		decode: func(c *gin.Context) (*models.Project, bool) {
			if _, ok := bindProject(c); !ok {
				return nil, false
			}
			return &models.Project{}, true // the service builds the project from the input
		},
		authorize: func(c *gin.Context, op externalIDOp, stored *models.Project) bool {
			if stored == nil {
				return true // a create: apply resolves the landing Workspace
			}
			if !a.requireVisible(c, "projects", stored.WorkspaceID, projectNotFound) {
				return false
			}
			if op == externalIDApply {
				return a.requireInWorkspace(c, authz.Write("projects"), stored.WorkspaceID)
			}
			return true
		},
		apply: func(c *gin.Context, extID string, _ *models.Project, managedBy string) (services.ApplyResult[models.Project], error) {
			var none services.ApplyResult[models.Project]
			attrs, ok := bindProject(c)
			if !ok {
				return none, errors.New("bad request")
			}
			in := attrs.ProjectInput
			in.ExternalRef = &models.ExternalRef{ExternalID: extID, ManagedBy: managedBy}
			svc := a.service.ProjectsService()
			if _, err := services.ResolveExternalID(a.service.DB, services.ExternalKindProject, extID); errors.Is(err, services.ErrExternalIDNotFound) {
				ws, ok := a.resolveCreateWorkspace(c, "projects", in.WorkspaceID)
				if !ok {
					return none, errors.New("workspace refused")
				}
				in.WorkspaceID = &ws
			}
			p, created, err := svc.ApplyByExternalID(c.Request.Context(), actingUser(c), extID, in)
			if err != nil {
				writeProjectError(c, err)
				return none, err
			}
			projectChanged(c)
			return services.ApplyResult[models.Project]{Object: p, Created: created, Changed: true}, nil
		},
		load: func(c *gin.Context, id uint) (*models.Project, error) {
			return a.service.ProjectsService().Get(c.Request.Context(), actingUser(c), id)
		},
		remove: func(c *gin.Context, p *models.Project) error {
			return a.service.ProjectsService().Delete(c.Request.Context(), actingUser(c), p.ID)
		},
		serialize: func(p *models.Project) interface{} { return serializeProject(p) },
		idOf:      func(p *models.Project) uint { return p.ID },
		updatedAt: func(p *models.Project) time.Time { return p.UpdatedAt },
	}
}

// requireProjectsEnabled answers 402 in Community Edition before a route
// that looks anything up.
func (a *API) requireProjectsEnabled(c *gin.Context) {
	if !a.service.ProjectsService().Enabled() {
		writeProjectError(c, projects.ErrEnterpriseFeature)
		return
	}
	c.Next()
}

// registerProjectRoutes registers the project routes on v1.
func (a *API) registerProjectRoutes(v1 *permRouter) {
	ws := v1.InWorkspace()
	ws.GET("/projects", authz.Read("projects"), a.listProjects)
	ws.POST("/projects", authz.Write("projects"), a.createProject)
	ws.GET("/projects/:id", authz.Read("projects"), a.getProject)
	ws.PATCH("/projects/:id", authz.Write("projects"), a.updateProject)
	ws.DELETE("/projects/:id", authz.Delete("projects"), a.deleteProject)
	ws.POST("/projects/:id/archive", authz.Write("projects"), a.archiveProject)
	ws.POST("/projects/:id/unarchive", authz.Write("projects"), a.unarchiveProject)
	ws.GET("/projects/:id/assets", authz.Read("projects"), a.getProjectAssets)
	ws.PUT("/projects/:id/assets", authz.Write("projects"), a.setProjectAssets)
	ws.GET("/projects/:id/roles", authz.Read("projects"), a.getProjectRoles)
	ws.PUT("/projects/:id/roles", authz.Write("projects"), a.setProjectRoles)
	ws.GET("/projects/:id/invites", authz.Read("projects"), a.listProjectInvites)
	ws.POST("/projects/:id/invites", authz.Write("projects"), a.createProjectInvite)
	ws.POST("/project-invites/:id/resend", authz.Write("projects"), a.resendProjectInvite)
	ws.DELETE("/project-invites/:id", authz.Write("projects"), a.revokeProjectInvite)
	a.registerProjectMemberRoutes(ws)

	// By external_id: PUT (apply) and GET. DELETE is not registered: the
	// generic route emits its own deleted event beside the service's.
	h := a.projectExternalIDRoutes()
	h.mustBeComplete()
	h.api = a
	path := "/projects/by-external-id/*" + externalIDParam
	ws.PUT(path, authz.Write("projects"), a.requireProjectsEnabled, h.put)
	ws.GET(path, authz.Read("projects"), a.requireProjectsEnabled, h.get)

	// Settings are global configuration: projects write anywhere is not
	// enough, so they need the global grant.
	v1.GET("/project-settings", authz.Read("projects"), a.getProjectSettings)
	v1.PUT("/project-settings", authz.Write("projects"), a.updateProjectSettings)
}
