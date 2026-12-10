// Package rbac defines role-based access control for the management API:
// roles are named bundles of catalogue permissions (see pkg/authz), bound to
// users or groups; a user's effective permissions are the union across their
// direct bindings and the bindings of every group they belong to.
//
// Community Edition ships a permissive stub that reproduces the historical
// admin-or-not behaviour: an admin user resolves to the wildcard, anyone
// else to nothing, and every management call answers ErrEnterpriseFeature.
// Enterprise Edition registers the real implementation via the factory.
package rbac

import (
	"context"
	"errors"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// ErrEnterpriseFeature is returned by Community Edition for every management call.
var ErrEnterpriseFeature = errors.New("role-based access control is an Enterprise Edition feature - visit https://tyk.io/ai-studio/pricing for more information")

// Rule and lookup errors shared by both editions.
var (
	ErrNotFound          = errors.New("not found")
	ErrSystemRole        = errors.New("system roles cannot be modified or deleted; clone the role to customise it")
	ErrLastOwner         = errors.New("the last Owner cannot be removed")
	ErrOwnerUserOnly     = errors.New("the Owner role can only be assigned to users, not teams")
	ErrOwnerRequired     = errors.New("only an Owner can assign or remove the Owner role")
	ErrInvalidPermission = errors.New("invalid permission")
	ErrInvalidSubject    = errors.New("invalid binding subject")
	ErrDuplicateRole     = errors.New("a role with that name already exists")
	ErrDuplicateBinding  = errors.New("that role is already assigned to this subject")
	ErrHostManaged       = errors.New("this role is assigned by the application AI Studio is embedded in; change it there")
	// ErrInvalidScope: a binding scope other than global or an existing
	// Workspace (canonical id); see WorkspaceScopeID.
	ErrInvalidScope = errors.New("invalid binding scope: use no scope, or scope_type \"workspace\" with the id of an existing Workspace")
	// ErrOwnerScopeForbidden: the Owner role is always global (decision D3).
	ErrOwnerScopeForbidden = errors.New("the Owner role cannot be assigned within a Workspace")
	// ErrServiceAccountOwner refuses the Owner role for a service account
	// (Enterprise; answered 409 service_account, like the other Owner
	// rules).
	ErrServiceAccountOwner = errors.New("the Owner role cannot be given to a service account")
	// ErrProjectRole refuses editing, cloning, deleting or binding the
	// Project Lead and Project Coordinator roles (DESIGN D13): they are
	// fixed, and assigned only on a project's page.
	ErrProjectRole = errors.New("the Project Lead and Project Coordinator roles are fixed: they are assigned on a project's page (PUT /projects/{id}/roles), never through role bindings, and cannot be edited, cloned or deleted")
)

// No grant beyond your own (E-H2): unless the caller is a full
// administrator, a role it creates or edits and a role it binds hold only
// permissions it holds itself (in the binding's Workspace for a scoped
// binding). Both errors are answered 403 permission_denied.
var (
	// ErrGrantBeyondOwn: the caller lacks permissions it tried to grant;
	// returned as a *GrantBeyondOwnError naming them.
	ErrGrantBeyondOwn = errors.New("you can only grant permissions you hold yourself")
	// ErrFullAdminRequired: assigning or removing a role that holds every
	// permission (Administrator, or any other wildcard role) needs a full
	// administrator.
	ErrFullAdminRequired = errors.New("only a full administrator can assign or remove the Administrator role or another role holding every permission")
)

// GrantBeyondOwnError is ErrGrantBeyondOwn with the permissions the caller
// lacks.
type GrantBeyondOwnError struct {
	Missing []string
}

func (e *GrantBeyondOwnError) Error() string {
	return ErrGrantBeyondOwn.Error() + "; missing: " + strings.Join(e.Missing, ", ")
}

// Is makes errors.Is(err, ErrGrantBeyondOwn) match.
func (e *GrantBeyondOwnError) Is(target error) bool { return target == ErrGrantBeyondOwn }

// Subject identifies who a role is bound to.
type Subject struct {
	Type string // models.RoleBindingSubjectUser | models.RoleBindingSubjectGroup
	ID   uint
}

// RoleInput is the payload for creating or updating a custom role.
type RoleInput struct {
	Name        string
	Description string
	Permissions []string
}

// BindingInput is the payload for assigning a role.
type BindingInput struct {
	Subject   Subject
	RoleID    uint
	ScopeType string
	ScopeID   string
}

// Binding scope types. A binding with an empty scope is global and covers
// every Workspace (decision D1).
const (
	ScopeTypeGlobal    = ""
	ScopeTypeWorkspace = "workspace"
)

// BindingFilter narrows ListBindings. Zero values mean "no filter".
type BindingFilter struct {
	SubjectType string
	SubjectID   uint
	RoleID      uint
	// ScopeType and ScopeID filter by binding scope. ScopeType "" means no
	// filter (it does not select global bindings only; GlobalOnly does).
	ScopeType string
	ScopeID   string
	// GlobalOnly keeps global bindings only (IsGlobalBinding).
	GlobalOnly bool
}

// RoleSummary is the compact role shape returned alongside users, groups and
// the caller's own identity. Via and GroupID say how a user came to hold it.
type RoleSummary struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsSystem  bool   `json:"is_system"`
	Via       string `json:"via,omitempty"`        // "direct" | "group" | "host" (direct, assigned by the host application)| "group"
	GroupID   uint   `json:"group_id,omitempty"`   // when Via == "group"
	GroupName string `json:"group_name,omitempty"` // when Via == "group"
}

// PermissionSource says which binding granted a permission: the role, whether
// the user holds it directly or through a team, and that team's name.
type PermissionSource struct {
	RoleID    uint   `json:"role_id"`
	RoleName  string `json:"role_name"`
	Via       string `json:"via"`                  // "direct" | "group"
	GroupID   uint   `json:"group_id,omitempty"`   // when Via == "group"
	GroupName string `json:"group_name,omitempty"` // when Via == "group"
}

// Effective is a user's resolved access: the permission set, the roles that
// produced it, and per permission (as listed by Permissions.List()) the
// bindings that granted it.
type Effective struct {
	Permissions authz.Set
	Roles       []RoleSummary
	Sources     map[string][]PermissionSource
	// Workspaces is the access the user holds only inside a Workspace, from
	// Workspace-scoped bindings, keyed by Workspace id. Global access
	// (above) covers every Workspace and is not repeated here. Empty in CE.
	Workspaces map[uint]WorkspaceEffective
	// ProjectRoles are the project roles the user holds ("Project Lead of
	// <project>"), each adding its fixed set on that project only. Empty in
	// CE.
	ProjectRoles []ProjectRoleGrant
}

// ProjectRoleGrant is one project role in the effective-permissions view.
type ProjectRoleGrant struct {
	ProjectID   uint   `json:"project_id"`
	ProjectName string `json:"project_name"`
	BudgetCode  string `json:"budget_code"`
	WorkspaceID uint   `json:"workspace_id"`
	Role        string `json:"role"`      // models.ProjectRoleLead or ProjectRoleCoordinator
	RoleSlug    string `json:"role_slug"` // models.SystemRoleProjectLead or ...Coordinator
	RoleName    string `json:"role_name"` // "Project Lead"
	Label       string `json:"label"`     // "Project Lead of <project>"
}

// ProjectRoleNames are the display names of the project roles, by role.
var ProjectRoleNames = map[string]string{
	models.ProjectRoleLead:        "Project Lead",
	models.ProjectRoleCoordinator: "Project Coordinator",
}

// ProjectRoleAction is one action of the DESIGN section 10 matrix that a
// project role allows, on the assigned project only.
type ProjectRoleAction struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// The project role actions (DESIGN section 10). They are not catalogue
// permissions: nothing grants them but a project role, and only on the
// assigned project.
var (
	ProjectActionRead = ProjectRoleAction{Key: "project:read",
		Label: "View the project, its assets, Leads and Coordinators, members, invites, budget report, governance views and exports"}
	ProjectActionInvites = ProjectRoleAction{Key: "project:invites",
		Label: "Invite people to the project; resend and revoke its invites"}
	ProjectActionMembers = ProjectRoleAction{Key: "project:members",
		Label: "Suspend, reactivate and remove the project's members"}
	ProjectActionAssets = ProjectRoleAction{Key: "project:assets",
		Label: "Edit the project's assets: add only assets they could use in an App of their own, remove any; the privacy check always applies"}
	ProjectActionAllocations = ProjectRoleAction{Key: "project:allocations",
		Label: "Set the project's default and per-member allocations"}
)

// ProjectRoleActions lists, by role slug, exactly what each project role
// allows on its assigned project. Everything else (name, budget code,
// Workspace, budget ceiling, period, enforcement and reset, archive,
// delete, Leads and Coordinators, edge pushes, settings) needs projects
// write.
var ProjectRoleActions = map[string][]ProjectRoleAction{
	models.SystemRoleProjectCoordinator: {ProjectActionRead, ProjectActionInvites, ProjectActionMembers},
	models.SystemRoleProjectLead:        {ProjectActionRead, ProjectActionInvites, ProjectActionMembers, ProjectActionAssets, ProjectActionAllocations},
}

// ProjectRoleSlugOf maps a project role to its role slug.
func ProjectRoleSlugOf(role string) string {
	switch role {
	case models.ProjectRoleLead:
		return models.SystemRoleProjectLead
	case models.ProjectRoleCoordinator:
		return models.SystemRoleProjectCoordinator
	}
	return ""
}

// ProjectRoleGrants builds the effective-permissions entries of a user's
// project roles.
func ProjectRoleGrants(rows []models.UserProjectRole) []ProjectRoleGrant {
	out := make([]ProjectRoleGrant, 0, len(rows))
	for _, r := range rows {
		name := ProjectRoleNames[r.Role]
		if name == "" {
			continue
		}
		out = append(out, ProjectRoleGrant{
			ProjectID: r.ProjectID, ProjectName: r.ProjectName, BudgetCode: r.BudgetCode,
			WorkspaceID: r.WorkspaceID, Role: r.Role, RoleSlug: ProjectRoleSlugOf(r.Role),
			RoleName: name, Label: name + " of " + r.ProjectName,
		})
	}
	return out
}

// WorkspaceEffective is the access Workspace-scoped bindings grant inside
// one Workspace: the roles, the resulting set (stamped resources only,
// decision D2) and per permission the bindings that granted it.
type WorkspaceEffective struct {
	Permissions authz.Set
	Roles       []RoleSummary
	Sources     map[string][]PermissionSource
}

// RoleCounts is how many users and groups hold a role directly.
type RoleCounts struct {
	Users  int64 `json:"users"`
	Groups int64 `json:"groups"`
}

// Service is the RBAC contract shared by both editions.
type Service interface {
	// Enabled reports whether fine-grained roles are active: an Enterprise
	// build whose licence carries the feature. When false, Resolve applies
	// the admin-or-not rule and management calls return ErrEnterpriseFeature.
	Enabled() bool

	// SetLicenseCheck installs the licence entitlement probe. nil means
	// "no licensing service" (tests, CE), which the enterprise implementation
	// treats as enabled and the community stub ignores.
	SetLicenseCheck(check func() bool)

	// Resolve computes the user's global effective permission set: what
	// unscoped bindings grant, covering every Workspace. The authorization
	// middleware uses ResolveGrants, whose Global is this set.
	Resolve(ctx context.Context, user *models.User) (authz.Set, error)

	// ResolveGrants computes the user's global set (what Resolve returns)
	// and, per Workspace, the permissions Workspace-scoped bindings grant
	// there. The authorization middleware calls it at most once per request.
	ResolveGrants(ctx context.Context, user *models.User) (authz.Grants, error)

	// EffectivePermissions returns the set and the roles behind it.
	EffectivePermissions(ctx context.Context, userID uint) (*Effective, error)

	// Roles.
	ListRoles(ctx context.Context) ([]models.Role, map[uint]RoleCounts, error)
	GetRole(ctx context.Context, id uint) (*models.Role, error)
	CreateRole(ctx context.Context, actor *models.User, in RoleInput) (*models.Role, error)
	UpdateRole(ctx context.Context, actor *models.User, id uint, in RoleInput) (*models.Role, error)
	DeleteRole(ctx context.Context, actor *models.User, id uint) error
	CloneRole(ctx context.Context, actor *models.User, id uint, name string) (*models.Role, error)

	// Bindings.
	ListBindings(ctx context.Context, f BindingFilter) ([]models.RoleBinding, error)
	CreateBinding(ctx context.Context, actor *models.User, in BindingInput) (*models.RoleBinding, error)
	DeleteBinding(ctx context.Context, actor *models.User, id uint) error
	// DeleteBindingsForSubject removes every binding for a user or group;
	// called when the subject itself is deleted. No-op in CE.
	DeleteBindingsForSubject(ctx context.Context, s Subject) error
	// RolesForSubjects batch-loads the directly bound roles for many subjects
	// so list endpoints avoid N+1 queries. Empty map in CE.
	RolesForSubjects(ctx context.Context, subjectType string, ids []uint) (map[uint][]models.Role, error)

	// SetFullAdmin adds or removes the Administrator binding for a user so
	// the legacy is_admin flag keeps working through the user API. No-op in
	// CE, where the user service writes the flag directly.
	SetFullAdmin(ctx context.Context, actor *models.User, userID uint, on bool) error
	// SyncAdminFlag recomputes users.is_admin from bindings for the given
	// users (all users when none given). Called after group membership
	// changes and SSO logins. No-op in CE.
	SyncAdminFlag(ctx context.Context, userIDs ...uint) error
	// IsLastOwner reports whether the user is the only Owner, and therefore
	// cannot be deleted or demoted. Always false in CE.
	IsLastOwner(ctx context.Context, userID uint) (bool, error)
	// IsOwner reports whether the user holds the Owner role directly, which
	// alone may see and manage the licence. Without roles (CE, or roles
	// unlicensed) the Super Admin is the Owner (IsSuperAdminUser).
	IsOwner(ctx context.Context, userID uint) (bool, error)
	// SyncHostRoles makes the user's host-managed role bindings (direct,
	// global, Source RoleBindingSourceHost) match the role slugs the host
	// application gives. Unknown slugs are logged and skipped; a role the
	// user already holds through an administrator's binding is left to
	// that binding; the last Owner binding is never removed. It writes
	// nothing when they already match, and reports whether it changed
	// anything. No-op in CE.
	SyncHostRoles(ctx context.Context, userID uint, slugs []string) (bool, error)
	// HasDirectAdministrator reports whether the user holds the
	// Administrator or Owner role directly (not through a team): what the
	// host's Admin flag controls. False in CE.
	HasDirectAdministrator(ctx context.Context, userID uint) (bool, error)

	// Seed creates the system roles and migrates legacy admin flags into
	// bindings. Idempotent. No-op in CE.
	Seed(ctx context.Context) error
	// RefreshSystemRoles recomputes the permissions of the computed system
	// roles (Editor, Viewer, Auditor) from the catalogue. Called after a
	// plugin registers or removes permission resources at runtime, so the
	// roles reflect the catalogue without a restart. No-op in CE.
	RefreshSystemRoles(ctx context.Context) error
}
