package api

import (
	"context"
	"errors"
	"fmt"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// RBAC handlers are edition-neutral: they delegate to services/rbac and map
// ErrEnterpriseFeature onto 402 so the UI can tell "not licensed" apart from
// "not permitted".

// rbacErrorResponse maps service errors onto the authz error envelope.
func rbacErrorResponse(c *gin.Context, err error) {
	if _, exceeded := entitlements.AsExceeded(err); exceeded {
		he, _ := asHelperError(err)
		helpers.SendErrorResponse(c, he)
		return
	}
	switch {
	case errors.Is(err, rbac.ErrEnterpriseFeature):
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired(err.Error()))
	case errors.Is(err, rbac.ErrNotFound):
		c.JSON(http.StatusNotFound, authz.Body("Not Found", err.Error(), ""))
	case errors.Is(err, rbac.ErrProjectRole):
		c.JSON(http.StatusConflict, authz.Body("Project Role", err.Error(), authz.CodeProjectRoleFixed))
	case errors.Is(err, rbac.ErrSystemRole):
		c.JSON(http.StatusConflict, authz.Body("System Role", err.Error(), authz.CodeSystemRole))
	case errors.Is(err, rbac.ErrLastOwner):
		c.JSON(http.StatusConflict, authz.Body("Last Owner", err.Error(), authz.CodeLastOwner))
	case errors.Is(err, rbac.ErrOwnerUserOnly):
		c.JSON(http.StatusConflict, authz.Body("Owner Is User-Only", err.Error(), authz.CodeOwnerUserOnly))
	case errors.Is(err, rbac.ErrServiceAccountOwner):
		c.JSON(http.StatusConflict, authz.Body("Service Account", err.Error(), services.ServiceAccountCode))
	case errors.Is(err, rbac.ErrOwnerRequired):
		c.JSON(http.StatusForbidden, authz.Body("Owner Required", err.Error(), authz.CodeOwnerRequired))
	case errors.Is(err, rbac.ErrGrantBeyondOwn), errors.Is(err, rbac.ErrFullAdminRequired):
		c.JSON(http.StatusForbidden, authz.Body("Forbidden", err.Error(), authz.CodePermissionDenied))
	case errors.Is(err, rbac.ErrOwnerScopeForbidden):
		c.JSON(http.StatusConflict, authz.Body("Owner Is Global", err.Error(), authz.CodeOwnerScopeForbidden))
	case errors.Is(err, rbac.ErrInvalidScope):
		c.JSON(http.StatusUnprocessableEntity, authz.Body("Invalid Workspace", err.Error(), authz.CodeInvalidWorkspace))
	case errors.Is(err, rbac.ErrHostManaged):
		c.JSON(http.StatusConflict, authz.Body("Assigned By The Host Application", err.Error(), ""))
	case errors.Is(err, rbac.ErrDuplicateRole), errors.Is(err, rbac.ErrDuplicateBinding):
		c.JSON(http.StatusConflict, authz.Body("Conflict", err.Error(), ""))
	case errors.Is(err, rbac.ErrInvalidPermission), errors.Is(err, rbac.ErrInvalidSubject):
		c.JSON(http.StatusBadRequest, authz.Body("Bad Request", err.Error(), ""))
	default:
		c.JSON(http.StatusInternalServerError, authz.Body("Internal Server Error", err.Error(), ""))
	}
}

func rbacBadRequest(c *gin.Context, detail string) {
	c.JSON(http.StatusBadRequest, authz.Body("Bad Request", detail, ""))
}

// --- response shapes ---------------------------------------------------------

// RoleAttributes is the role payload.
// @Description Role attributes
type RoleAttributes struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	IsSystem    bool   `json:"is_system"`
	// ProjectRole marks the Project Lead and Project Coordinator roles:
	// read-only here, held on assigned projects only and assigned on a
	// project's page, never through role bindings (DESIGN D13). They hold
	// no catalogue permissions; ProjectActions lists exactly what they
	// allow on the assigned project.
	ProjectRole    bool                     `json:"project_role"`
	ProjectActions []rbac.ProjectRoleAction `json:"project_actions,omitempty"`
	Permissions    []string                 `json:"permissions"`
	// OrphanedPermissions are held permissions whose resource is not in the
	// catalogue right now: grants on a plugin that is uninstalled or not
	// loaded. They stay on the role and take effect again when the plugin
	// returns; the role editor lists them separately.
	OrphanedPermissions []string  `json:"orphaned_permissions"`
	UsersCount          int64     `json:"users_count"`
	GroupsCount         int64     `json:"groups_count"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// RoleResponse wraps a role in the JSON:API-style envelope used across the API.
// @Description Role response model
type RoleResponse struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Attributes RoleAttributes `json:"attributes"`
}

// RoleBindingAttributes is the binding payload.
// @Description Role binding attributes
type RoleBindingAttributes struct {
	SubjectType string            `json:"subject_type"`
	SubjectID   uint              `json:"subject_id"`
	RoleID      uint              `json:"role_id"`
	Role        *rbac.RoleSummary `json:"role,omitempty"`
	ScopeType   string            `json:"scope_type"`
	ScopeID     string            `json:"scope_id"`
	// Source is "host" for a binding the host application manages
	// (read-only here), empty otherwise.
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
}

// RoleBindingResponse wraps a binding.
// @Description Role binding response model
type RoleBindingResponse struct {
	Type       string                `json:"type"`
	ID         string                `json:"id"`
	Attributes RoleBindingAttributes `json:"attributes"`
}

// EffectiveAccessResponse is a user's resolved access. Sources maps each
// entry of Permissions to the bindings (role, direct or via team) that grant it.
// @Description Effective permissions for a user
type EffectiveAccessResponse struct {
	UserID         uint                               `json:"user_id"`
	Permissions    []string                           `json:"permissions"`
	Roles          []rbac.RoleSummary                 `json:"roles"`
	Sources        map[string][]rbac.PermissionSource `json:"sources"`
	IsFullAdmin    bool                               `json:"is_full_admin"`
	HasAdminAccess bool                               `json:"has_admin_access"`
	Enabled        bool                               `json:"enabled"`
	// AdminNavHint tells the UI to show the admin navigation: the user holds
	// some permission, globally or within a Workspace. A UI hint only: it is
	// not users.is_admin, and nothing on the server authorizes on it.
	AdminNavHint bool `json:"admin_nav_hint"`
	// Workspaces lists the access Workspace-scoped bindings grant, per
	// Workspace (Enterprise). Permissions above are global and cover every
	// Workspace; they are not repeated here.
	Workspaces []WorkspaceAccess `json:"workspaces"`
	// ProjectRoles lists the user's project roles ("Project Lead of
	// <project>"), each adding its fixed set on that project only
	// (Enterprise).
	ProjectRoles []rbac.ProjectRoleGrant `json:"project_roles"`
}

func serializeRole(r *models.Role, counts rbac.RoleCounts) RoleResponse {
	perms := []string(r.Permissions)
	if perms == nil {
		perms = []string{}
	}
	orphaned := []string{}
	for _, p := range perms {
		if !authz.Permission(p).Valid() {
			orphaned = append(orphaned, p)
		}
	}
	return RoleResponse{
		Type: "role",
		ID:   strconv.FormatUint(uint64(r.ID), 10),
		Attributes: RoleAttributes{
			Name:                r.Name,
			Slug:                r.Slug,
			Description:         r.Description,
			IsSystem:            r.IsSystem,
			ProjectRole:         models.IsProjectRoleSlug(r.Slug),
			ProjectActions:      rbac.ProjectRoleActions[r.Slug],
			Permissions:         perms,
			OrphanedPermissions: orphaned,
			UsersCount:          counts.Users,
			GroupsCount:         counts.Groups,
			CreatedAt:           r.CreatedAt,
			UpdatedAt:           r.UpdatedAt,
		},
	}
}

func roleSummaryOf(r *models.Role) *rbac.RoleSummary {
	if r == nil {
		return nil
	}
	return &rbac.RoleSummary{ID: r.ID, Name: r.Name, Slug: r.Slug, IsSystem: r.IsSystem}
}

func serializeBinding(b *models.RoleBinding) RoleBindingResponse {
	return RoleBindingResponse{
		Type: "role_binding",
		ID:   strconv.FormatUint(uint64(b.ID), 10),
		Attributes: RoleBindingAttributes{
			SubjectType: b.SubjectType,
			SubjectID:   b.SubjectID,
			RoleID:      b.RoleID,
			Role:        roleSummaryOf(b.Role),
			ScopeType:   b.ScopeType,
			ScopeID:     b.ScopeID,
			Source:      b.Source,
			CreatedAt:   b.CreatedAt,
		},
	}
}

func effectiveResponse(userID uint, eff *rbac.Effective, enabled bool, names map[uint]string) EffectiveAccessResponse {
	roles := eff.Roles
	if roles == nil {
		roles = []rbac.RoleSummary{}
	}
	sources := eff.Sources
	if sources == nil {
		sources = map[string][]rbac.PermissionSource{}
	}
	projectRoles := eff.ProjectRoles
	if projectRoles == nil {
		projectRoles = []rbac.ProjectRoleGrant{}
	}
	return EffectiveAccessResponse{
		UserID:         userID,
		Permissions:    eff.Permissions.List(),
		Roles:          roles,
		Sources:        sources,
		IsFullAdmin:    eff.Permissions.IsFullAdmin(),
		HasAdminAccess: !eff.Permissions.IsEmpty(),
		AdminNavHint:   !eff.Permissions.IsEmpty() || len(eff.Workspaces) > 0 || len(projectRoles) > 0,
		Enabled:        enabled,
		Workspaces:     workspaceAccessList(eff.Workspaces, names),
		ProjectRoles:   projectRoles,
	}
}

// workspaceAccessList orders an Effective's per-Workspace section by
// Workspace id for the API.
func workspaceAccessList(ws map[uint]rbac.WorkspaceEffective, names map[uint]string) []WorkspaceAccess {
	out := make([]WorkspaceAccess, 0, len(ws))
	for id, we := range ws {
		out = append(out, WorkspaceAccess{ID: id, Name: names[id], Permissions: we.Permissions.List(), Roles: we.Roles, Sources: we.Sources})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// effectiveAccess builds the effective-access response for a user,
// resolving the names of the Workspaces they hold scoped roles in.
func (a *API) effectiveAccess(ctx context.Context, userID uint, eff *rbac.Effective) EffectiveAccessResponse {
	ids := make([]uint, 0, len(eff.Workspaces))
	for id := range eff.Workspaces {
		ids = append(ids, id)
	}
	return effectiveResponse(userID, eff, a.service.Authz().Enabled(), a.service.WorkspaceNames(ctx, ids))
}

func parseUintParam(c *gin.Context, name string) (uint, bool) {
	v, err := strconv.ParseUint(c.Param(name), 10, 64)
	if err != nil || v == 0 {
		rbacBadRequest(c, "invalid "+name)
		return 0, false
	}
	return uint(v), true
}

// --- catalogue and self ------------------------------------------------------

// PermissionCatalogueResponse is the catalogue the role editor renders.
// @Description Permission catalogue
type PermissionCatalogueResponse struct {
	Enabled   bool             `json:"enabled"`
	Groups    []string         `json:"groups"`
	Resources []authz.Resource `json:"resources"`
	Actions   []authz.Action   `json:"actions"`
	// Version changes whenever a plugin registers or removes permission
	// resources, so clients can tell a cached catalogue is stale.
	Version uint64 `json:"version"`
}

// @Summary Get the permission catalogue
// @Description Lists every resource and action roles can grant. Available in both editions; "enabled" reports whether roles are active.
// @Tags rbac
// @Produce json
// @Success 200 {object} PermissionCatalogueResponse
// @Router /rbac/permissions [get]
// @Security BearerAuth
func (a *API) getPermissionCatalogue(c *gin.Context) {
	version := authz.Version()
	c.Header("ETag", fmt.Sprintf(`"catalogue-%d"`, version))
	c.JSON(http.StatusOK, PermissionCatalogueResponse{
		Enabled:   a.service.Authz().Enabled(),
		Groups:    authz.Groups,
		Resources: authz.Catalogue(),
		Actions:   authz.Actions,
		Version:   version,
	})
}

// @Summary Get my effective access
// @Description Returns the caller's effective permissions and the roles that grant them.
// @Tags rbac
// @Produce json
// @Success 200 {object} EffectiveAccessResponse
// @Router /rbac/me [get]
// @Security BearerAuth
func (a *API) getMyAccess(c *gin.Context) {
	user, ok := auth.UserFromContext(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, authz.Unauthenticated())
		return
	}
	eff, err := a.service.Authz().EffectivePermissions(c.Request.Context(), user.ID)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusOK, a.effectiveAccess(c.Request.Context(), user.ID, eff))
}

// @Summary Get a user's effective access
// @Tags rbac
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} EffectiveAccessResponse
// @Router /rbac/users/{id}/effective [get]
// @Security BearerAuth
func (a *API) getUserEffectiveAccess(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	eff, err := a.service.Authz().EffectivePermissions(c.Request.Context(), id)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusOK, a.effectiveAccess(c.Request.Context(), id, eff))
}

// --- roles ---------------------------------------------------------------------

// RoleInput is the create/update payload for a role.
// @Description Role input model
type RoleInput struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

// @Summary List roles
// @Tags rbac
// @Produce json
// @Success 200 {object} map[string][]RoleResponse
// @Router /rbac/roles [get]
// @Security BearerAuth
func (a *API) listRoles(c *gin.Context) {
	roles, counts, err := a.service.Authz().ListRoles(c.Request.Context())
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	out := make([]RoleResponse, 0, len(roles))
	for i := range roles {
		out = append(out, serializeRole(&roles[i], counts[roles[i].ID]))
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Get a role
// @Tags rbac
// @Produce json
// @Param id path int true "Role ID"
// @Success 200 {object} map[string]RoleResponse
// @Router /rbac/roles/{id} [get]
// @Security BearerAuth
func (a *API) getRole(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	role, err := a.service.Authz().GetRole(c.Request.Context(), id)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	_, counts, err := a.service.Authz().ListRoles(c.Request.Context())
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeRole(role, counts[role.ID])})
}

// @Summary Create a custom role
// @Tags rbac
// @Accept json
// @Produce json
// @Param role body RoleInput true "Role"
// @Success 201 {object} map[string]RoleResponse
// @Router /rbac/roles [post]
// @Security BearerAuth
func (a *API) createRole(c *gin.Context) {
	var in RoleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	actor, _ := auth.UserFromContext(c)
	role, err := a.service.Authz().CreateRole(c.Request.Context(), actor, rbac.RoleInput(in))
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": serializeRole(role, rbac.RoleCounts{})})
}

// @Summary Update a custom role
// @Tags rbac
// @Accept json
// @Produce json
// @Param id path int true "Role ID"
// @Param role body RoleInput true "Role"
// @Success 200 {object} map[string]RoleResponse
// @Router /rbac/roles/{id} [patch]
// @Security BearerAuth
func (a *API) updateRole(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var in RoleInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	// An omitted name, description or permissions keeps the stored one:
	// a rename must not leave the role with no permissions.
	present, err := boundBodyKeys(c)
	if err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	stored, err := a.service.Authz().GetRole(c.Request.Context(), id)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	base := RoleInput{Name: stored.Name, Description: stored.Description, Permissions: []string(stored.Permissions)}
	if err := patchOnto(&in, base, present); err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	actor, _ := auth.UserFromContext(c)
	role, err := a.service.Authz().UpdateRole(c.Request.Context(), actor, id, rbac.RoleInput(in))
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	_, counts, _ := a.service.Authz().ListRoles(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"data": serializeRole(role, counts[role.ID])})
}

// @Summary Delete a custom role
// @Description Deletes the role and every binding that references it.
// @Tags rbac
// @Param id path int true "Role ID"
// @Success 204
// @Router /rbac/roles/{id} [delete]
// @Security BearerAuth
func (a *API) deleteRole(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	actor, _ := auth.UserFromContext(c)
	if err := a.service.Authz().DeleteRole(c.Request.Context(), actor, id); err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// CloneRoleInput names the copy.
// @Description Clone role input
type CloneRoleInput struct {
	Name string `json:"name"`
}

// @Summary Clone a role
// @Description Creates a custom role with the same permissions. This is how system roles are customised.
// @Tags rbac
// @Accept json
// @Produce json
// @Param id path int true "Role ID"
// @Param body body CloneRoleInput true "New name"
// @Success 201 {object} map[string]RoleResponse
// @Router /rbac/roles/{id}/clone [post]
// @Security BearerAuth
func (a *API) cloneRole(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var in CloneRoleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	actor, _ := auth.UserFromContext(c)
	role, err := a.service.Authz().CloneRole(c.Request.Context(), actor, id, in.Name)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": serializeRole(role, rbac.RoleCounts{})})
}

// --- bindings ------------------------------------------------------------------

// RoleBindingInput assigns a role to a user or team.
// @Description Role binding input model
type RoleBindingInput struct {
	SubjectType string `json:"subject_type"`
	SubjectID   uint   `json:"subject_id"`
	RoleID      uint   `json:"role_id"`
	// ScopeType is empty for a global binding (every Workspace) or
	// "workspace"; ScopeID is then the Workspace id in canonical decimal
	// form ("7"). Managing scoped bindings needs roles:write globally (D10).
	ScopeType string `json:"scope_type"`
	ScopeID   string `json:"scope_id"`
}

// @Summary List role bindings
// @Tags rbac
// @Produce json
// @Param subject_type query string false "user or group"
// @Param subject_id query int false "Subject ID"
// @Param role_id query int false "Role ID"
// @Param scope_type query string false "global (unscoped bindings only) or workspace"
// @Param scope_id query string false "Workspace id (with scope_type=workspace)"
// @Success 200 {object} map[string][]RoleBindingResponse
// @Router /rbac/bindings [get]
// @Security BearerAuth
func (a *API) listRoleBindings(c *gin.Context) {
	f := rbac.BindingFilter{SubjectType: c.Query("subject_type")}
	if v := c.Query("subject_id"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			rbacBadRequest(c, "invalid subject_id")
			return
		}
		f.SubjectID = uint(n)
	}
	if v := c.Query("role_id"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			rbacBadRequest(c, "invalid role_id")
			return
		}
		f.RoleID = uint(n)
	}
	switch st := c.Query("scope_type"); st {
	case "":
	case "global":
		f.GlobalOnly = true
	case rbac.ScopeTypeWorkspace:
		f.ScopeType = st
	default:
		rbacBadRequest(c, "invalid scope_type: use global or workspace")
		return
	}
	if v := c.Query("scope_id"); v != "" {
		if _, ok := rbac.ParseWorkspaceScopeID(v); !ok || f.GlobalOnly {
			rbacBadRequest(c, "invalid scope_id")
			return
		}
		f.ScopeID = v
	}
	bindings, err := a.service.Authz().ListBindings(c.Request.Context(), f)
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	out := make([]RoleBindingResponse, 0, len(bindings))
	for i := range bindings {
		out = append(out, serializeBinding(&bindings[i]))
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Assign a role
// @Tags rbac
// @Accept json
// @Produce json
// @Param binding body RoleBindingInput true "Binding"
// @Success 201 {object} map[string]RoleBindingResponse
// @Router /rbac/bindings [post]
// @Security BearerAuth
func (a *API) createRoleBinding(c *gin.Context) {
	var in RoleBindingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		rbacBadRequest(c, err.Error())
		return
	}
	actor, _ := auth.UserFromContext(c)
	// A role is an admin seat, for every member when bound to a team.
	var b *models.RoleBinding
	err := a.service.EntitlementsService().GuardUserChange(a.service.DB, func(tx *gorm.DB) error {
		var err error
		b, err = a.service.Authz().CreateBinding(rbac.WithTx(c.Request.Context(), tx), actor, rbac.BindingInput{
			Subject:   rbac.Subject{Type: in.SubjectType, ID: in.SubjectID},
			RoleID:    in.RoleID,
			ScopeType: in.ScopeType,
			ScopeID:   in.ScopeID,
		})
		return err
	})
	if err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": serializeBinding(b)})
}

// @Summary Remove a role assignment
// @Tags rbac
// @Param id path int true "Binding ID"
// @Success 204
// @Router /rbac/bindings/{id} [delete]
// @Security BearerAuth
func (a *API) deleteRoleBinding(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	actor, _ := auth.UserFromContext(c)
	if err := a.service.Authz().DeleteBinding(c.Request.Context(), actor, id); err != nil {
		rbacErrorResponse(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
