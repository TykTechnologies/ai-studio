package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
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
	ExpectedAgentTypes      []string   `json:"expected_agent_types"`
	AgentTypeMismatchAction string     `json:"agent_type_mismatch_action"` // flag or refuse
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
	expected := p.ExpectedAgentTypes
	if expected == nil {
		expected = []string{}
	}
	return ProjectResponse{
		Type: "projects",
		ID:   strconv.FormatUint(uint64(p.ID), 10),
		Attributes: ProjectResponseAttributes{
			WorkspaceID: p.WorkspaceID, Name: p.Name, BudgetCode: p.BudgetCode, Description: p.Description,
			Status: p.Status, MonthlyBudget: p.MonthlyBudget, BudgetPeriod: p.BudgetPeriod,
			BudgetStartDate: p.BudgetStartDate, Enforcement: p.Enforcement,
			DefaultMemberAllocation: p.DefaultMemberAllocation,
			ExpectedAgentTypes:      expected, AgentTypeMismatchAction: p.AgentTypeMismatchAction,
			CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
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
// (writeProjectRefusal), the service's sentinel errors
// (writeProjectErrorIfKnown), and 500 for the rest, which is logged: the
// answer does not say what it was.
func writeProjectError(c *gin.Context, err error) {
	if writeProjectErrorIfKnown(c, err) {
		return
	}
	logger.Errorf("projects: %s (id %q): %v", c.FullPath(), c.Param("id"), err)
	simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	c.Abort()
}

// writeProjectErrorIfKnown answers a projects service error it knows (a
// refusal, or one of the service's sentinels) and reports whether it did.
// It writes nothing for any other error, so a caller outside the projects
// API (the token-binding approval routes) keeps its own fallback. This is
// the one list of project errors.
func writeProjectErrorIfKnown(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if writeProjectRefusal(c, err) {
		return true
	}
	switch {
	case isQuotaExceeded(err):
		// A license limit (joining a project creates an App).
		ee, _ := entitlements.AsExceeded(err)
		helpers.SendErrorResponse(c, ee.HTTPError())
	case isWorkspaceNotFound(err):
		invalidWorkspace(c)
		return true
	case errors.Is(err, projects.ErrNotFound):
		projectNotFound(c)
	case errors.Is(err, projects.ErrInviteNotFound):
		simpleError(c, http.StatusNotFound, "Not Found", "Project invite not found")
	case errors.Is(err, projects.ErrInviteClosed):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, team_budget.ErrAllocationExceedsPool):
		logger.Warnf("projects: %s (id %q): %v", c.FullPath(), c.Param("id"), err)
		simpleError(c, http.StatusBadRequest, "Bad Request", teamBudgetRefusal(c, err))
	case errors.Is(err, projects.ErrValidation), errors.Is(err, models.ErrInvalidExternalID), errors.Is(err, models.ErrInvalidManagedBy):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, projects.ErrDuplicateBudgetCode), errors.Is(err, projects.ErrConflict),
		errors.Is(err, models.ErrExternalIDImmutable):
		simpleError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, projects.ErrForbidden), errors.Is(err, projects.ErrNotEligible):
		simpleError(c, http.StatusForbidden, "Forbidden", err.Error())
	case models.IsUniqueViolation(err):
		simpleError(c, http.StatusConflict, "Conflict", "another project has that external_id")
	default:
		return false
	}
	c.Abort()
	return true
}

// teamBudgetRefusal says why an allocation was refused. The error names the
// team and its amounts, which are for callers who may read team budgets
// (GET /groups/:id/budget); anyone else is told whom to ask.
func teamBudgetRefusal(c *gin.Context, err error) string {
	if authz.Can(c, authz.Read("groups")) {
		return err.Error()
	}
	return "The team's budget has no room for this allocation. Ask an administrator to raise the team's budget, " +
		"or a project Lead to lower the allocation, then try again."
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
	p, _, ok := a.loadProjectFor(c, perm, "")
	return p, ok
}

// loadProjectFor is loadVisibleProject for an action also open to a project
// role (DESIGN section 10): role is the least role that may do it ("" for
// none). full reports that the caller's grants cover the action on their
// own; when it is false the caller acts through their role on this
// project, and the handler limits the action to what the role may do.
//
// A role on the project makes it visible whatever the caller's Workspace
// bindings, on every project route: an action the role does not cover is
// refused 403 there. A caller with neither grants nor a role on the
// project gets the usual 404.
func (a *API) loadProjectFor(c *gin.Context, perm authz.Permission, role string) (p *models.Project, full bool, ok bool) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return nil, false, false
	}
	p, err := a.service.ProjectsService().Get(c.Request.Context(), actingUser(c), id)
	if err != nil {
		writeProjectError(c, err)
		return nil, false, false
	}
	if full, ok = a.mayOnProject(c, p, perm, role); ok {
		return p, full, true
	}
	if c.IsAborted() {
		return nil, false, false
	}
	if authz.ProjectRoleOf(c, p.ID) == "" && !a.requireVisible(c, "projects", p.WorkspaceID, projectNotFound) {
		return nil, false, false
	}
	if !c.IsAborted() {
		c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(perm))
	}
	return nil, false, false
}

// mayOnProject is the rule of loadProjectFor for a project that is loaded: ok
// reports that the caller may do the action, and full that their grants cover
// it on their own. It writes nothing, except a 500 when the Default workspace
// cannot be loaded (then both are false).
func (a *API) mayOnProject(c *gin.Context, p *models.Project, perm authz.Permission, role string) (full, ok bool) {
	full = a.visibleIn(c, "projects", p.WorkspaceID) &&
		(perm.Action() == authz.ActionRead || a.holdsIn(c, p.WorkspaceID, perm))
	if full || c.IsAborted() {
		return full, full
	}
	held := authz.ProjectRoleOf(c, p.ID)
	return false, role != "" && held != "" && authz.ProjectRoleSatisfies(held, role)
}

// projectRoleLimit refuses what a project role does not cover (403
// project_role_limit).
func projectRoleLimit(c *gin.Context, detail string) {
	c.AbortWithStatusJSON(http.StatusForbidden, authz.Body("Forbidden", detail, authz.CodeProjectRoleLimit))
}

// leadMayPatch reports whether a PATCH changes only what a Project Lead may
// set on their project: the default member allocation.
func leadMayPatch(attrs *ProjectAttributes) bool {
	rest := *attrs
	rest.DefaultMemberAllocation = nil
	rest.ClearDefaultMemberAllocation = false
	return reflect.DeepEqual(rest, ProjectAttributes{})
}

// projectRoleListIDs are the projects a list shows through the caller's
// project roles, beside its Workspace scope: those in the ?workspace_id
// filter when one is given (filter holds its stored forms), all otherwise.
func (a *API) projectRoleListIDs(c *gin.Context, filter []uint) ([]uint, bool) {
	ids, err := authz.ProjectRoleIDs(c)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return nil, false
	}
	if len(ids) == 0 || filter == nil {
		return ids, true
	}
	var kept []uint
	if err := a.service.DB.WithContext(c.Request.Context()).Model(&models.Project{}).
		Where("id IN ? AND workspace_id IN ?", ids, filter).Pluck("id", &kept).Error; err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return nil, false
	}
	return kept, true
}

// projectListWorkspaces is the Workspace filter of a project list: nil for
// every Workspace, else the Workspaces the caller's read covers (0 with the
// Default, whose objects may store 0), narrowed by ?workspace_id=. filter
// is that parameter's stored forms (nil without one).
func (a *API) projectListWorkspaces(c *gin.Context) (scope []uint, filter []uint, ok bool) {
	def, err := a.service.DefaultWorkspaceID()
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return nil, nil, false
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
	// scope nil: all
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
		return scope, nil, true
	}
	id, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || id == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "workspace_id must be a positive integer")
		return nil, nil, false
	}
	filter = expand([]uint{uint(id)})
	if scope == nil {
		return filter, filter, true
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
	return out, filter, true
}

// @Summary List projects
// @Description Projects in the Workspaces the caller can read, and those they are a Lead or Coordinator of, by name (Enterprise)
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
	ws, filter, ok := a.projectListWorkspaces(c)
	if !ok {
		return
	}
	// The projects the caller is a Lead or Coordinator of are listed
	// whatever their Workspace (a scope of nil lists everything already).
	var include []uint
	if ws != nil {
		if include, ok = a.projectRoleListIDs(c, filter); !ok {
			return
		}
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	list, total, err := a.service.ProjectsService().List(c.Request.Context(), actingUser(c), projects.ListOptions{
		WorkspaceIDs: ws, IncludeIDs: include, Status: c.Query("status"), Search: c.Query("search"), Page: page, PageSize: size,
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
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	setResourceVersionETag(c, p.UpdatedAt)
	c.JSON(http.StatusOK, gin.H{"data": serializeProject(p)})
}

// @Summary Update a project
// @Description Changes the attributes sent; omitted ones stay. clear_monthly_budget and clear_default_member_allocation set those to none. A different workspace_id is refused (409). A Project Lead of the project may change only the default member allocation (403 project_role_limit otherwise). Enterprise.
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
	stored, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectLead)
	if !ok {
		return
	}
	attrs, ok := bindProject(c)
	if !ok {
		return
	}
	if !full && !leadMayPatch(attrs) {
		projectRoleLimit(c, "a Project Lead may change only the default member allocation (default_member_allocation, clear_default_member_allocation); the rest needs projects write")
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
		var p *models.Project
		err := a.service.SyncMCPGrantsOnce(audit.WithActingUser(c.Request.Context(), currentUserID(c)), func(ctx context.Context) (err error) {
			p, err = op(ctx, actingUser(c), stored.ID)
			return err
		})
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
// @Description The asset set every member App holds (type: llm, tool, datasource, mcp_server, model_router, semantic_router, plugin_resource with id plugin_id:slug:instance_id), except those with left_out: chat_only is a tool with REST and MCP access off, which no App can hold. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectAssetsBody
// @Router /projects/{id}/assets [get]
// @Security BearerAuth
func (a *API) getProjectAssets(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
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
// @Description Replaces the asset set, validated as a whole with the App rules (existence, routers in the project's Workspace or the Default, privacy; a refusal names the asset). A Project Lead of the project may remove any asset but add only assets they could use in an App of their own (403 project_role_limit naming the asset). Enterprise.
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
	p, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectLead)
	if !ok {
		return
	}
	var body ProjectAssetsBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	if !full && !a.leadMayAddAssets(c, p.ID, body.Data) {
		return
	}
	assets, err := a.service.ProjectsService().SetAssets(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAssetsBody{Data: assets})
}

// leadMayAddAssets applies the Project Lead's limit to an asset set change:
// every asset it adds must be one the Lead could use in an App of their
// own (removals are free). It answers 400 for a malformed set and 403
// naming the first asset outside the Lead's entitlements, and reports
// whether the change may go on (the privacy and existence checks still
// follow, for everyone).
func (a *API) leadMayAddAssets(c *gin.Context, projectID uint, assets []projects.Asset) bool {
	next, err := projects.NormalizeAssets(assets)
	if err != nil {
		writeProjectError(c, err)
		return false
	}
	current, err := a.service.ProjectsService().GetAssets(c.Request.Context(), actingUser(c), projectID)
	if err != nil {
		writeProjectError(c, err)
		return false
	}
	held := make(map[projects.Asset]bool, len(current))
	for _, cur := range current {
		held[projects.Asset{Type: cur.Type, ID: cur.ID}] = true
	}
	var added []projects.Asset
	for _, n := range next {
		if !held[projects.Asset{Type: n.Type, ID: n.ID}] {
			added = append(added, n)
		}
	}
	denied, err := a.service.ProjectAssetNotEntitled(c.Request.Context(), actingUser(c), added)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		c.Abort()
		return false
	}
	if denied != nil {
		name := denied.Type + " " + denied.ID
		if denied.Name != "" {
			name += " (" + denied.Name + ")"
		}
		projectRoleLimit(c, "a Project Lead may add only assets they could use in an App of their own: "+name+" is not in your portal entitlements")
		return false
	}
	return true
}

// @Summary Get a project's Leads and Coordinators
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectRolesBody
// @Router /projects/{id}/roles [get]
// @Security BearerAuth
func (a *API) getProjectRoles(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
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
	// The settings are in the edge snapshot: edges become pending.
	if a.service.SystemEvents != nil {
		a.service.SystemEvents.EmitProjectSettingsChanged(currentUserID(c))
	}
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
	// Also open to Project Coordinators (reads and invites) and Leads
	// (assets and the default allocation) on their own projects; DESIGN
	// section 10.
	coordinator := ws.ProjectRole(authz.ProjectCoordinator)
	lead := ws.ProjectRole(authz.ProjectLead)
	coordinator.GET("/projects", authz.Read("projects"), a.listProjects)
	ws.POST("/projects", authz.Write("projects"), a.createProject)
	coordinator.GET("/projects/:id", authz.Read("projects"), a.getProject)
	lead.PATCH("/projects/:id", authz.Write("projects"), a.updateProject)
	ws.DELETE("/projects/:id", authz.Delete("projects"), a.deleteProject)
	ws.POST("/projects/:id/archive", authz.Write("projects"), a.archiveProject)
	ws.POST("/projects/:id/unarchive", authz.Write("projects"), a.unarchiveProject)
	coordinator.GET("/projects/:id/assets", authz.Read("projects"), a.getProjectAssets)
	lead.PUT("/projects/:id/assets", authz.Write("projects"), a.setProjectAssets)
	coordinator.GET("/projects/:id/roles", authz.Read("projects"), a.getProjectRoles)
	coordinator.GET("/projects/:id/older-edges", authz.Read("projects"), a.listProjectOlderEdges)
	ws.PUT("/projects/:id/roles", authz.Write("projects"), a.setProjectRoles)
	coordinator.GET("/projects/:id/invites", authz.Read("projects"), a.listProjectInvites)
	coordinator.POST("/projects/:id/invites", authz.Write("projects"), a.createProjectInvite)
	coordinator.POST("/project-invites/:id/resend", authz.Write("projects"), a.resendProjectInvite)
	coordinator.DELETE("/project-invites/:id", authz.Write("projects"), a.revokeProjectInvite)
	a.registerProjectMemberRoutes(ws)
	a.registerProjectBudgetRoutes(ws)
	a.registerProjectAssetRoutes(ws)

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
	v1.GET("/project-settings/older-edges", authz.Read("projects"), a.listOlderProjectEdges)
}
