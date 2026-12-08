package authz

import (
	"sort"

	"github.com/gin-gonic/gin"
)

// Project roles (DESIGN D13, section 10): a user's fixed per-project role,
// stored in project_roles and resolved beside the role bindings. A project
// role adds its fixed set on the assigned project only and never restricts
// what the user's bindings grant. The values match models.ProjectRoleLead
// and models.ProjectRoleCoordinator.
const (
	ProjectLead        = "lead"
	ProjectCoordinator = "coordinator"
)

// CodeProjectRoleLimit marks a refusal of something a project role does not
// cover (a Coordinator editing assets, a Lead adding an asset outside their
// own portal entitlements, a Lead changing a field only administrators set).
const CodeProjectRoleLimit = "project_role_limit"

// projectRoleRank orders the roles: a Lead has everything a Coordinator has.
func projectRoleRank(role string) int {
	switch role {
	case ProjectLead:
		return 2
	case ProjectCoordinator:
		return 1
	}
	return 0
}

// ProjectRoleSatisfies reports whether holding role covers an action open
// to min (a Lead covers a Coordinator action). An unknown or empty role
// covers nothing.
func ProjectRoleSatisfies(role, min string) bool {
	r := projectRoleRank(role)
	return r > 0 && r >= projectRoleRank(min)
}

// WithProjectRoles sets the lazy resolver of the user's project roles
// (project id → role). Without one the user holds none.
func (x *Context) WithProjectRoles(resolve func() (map[uint]string, error)) *Context {
	x.resolveProjects = resolve
	return x
}

// ProjectRoles resolves (once) and returns the user's project roles.
func (x *Context) ProjectRoles() (map[uint]string, error) {
	x.projectsOnce.Do(func() {
		if x.resolveProjects == nil {
			x.projectRoles = map[uint]string{}
			return
		}
		x.projectRoles, x.projectsErr = x.resolveProjects()
	})
	return x.projectRoles, x.projectsErr
}

// ProjectRole returns the user's role on the project ("" for none). Fails
// closed (none) on a resolution error.
func (x *Context) ProjectRole(projectID uint) string {
	roles, err := x.ProjectRoles()
	if err != nil {
		return ""
	}
	return roles[projectID]
}

// HoldsProjectRole reports whether the user holds a role covering min on
// any project. It is the route gate's capability check; the handler checks
// the project in the path.
func (x *Context) HoldsProjectRole(min string) bool {
	roles, err := x.ProjectRoles()
	if err != nil {
		return false
	}
	for _, r := range roles {
		if ProjectRoleSatisfies(r, min) {
			return true
		}
	}
	return false
}

// ProjectRoleOf returns the request user's role on the project ("" for
// none, and with no authorization context).
func ProjectRoleOf(c *gin.Context, projectID uint) string {
	if x, ok := FromContext(c); ok {
		return x.ProjectRole(projectID)
	}
	return ""
}

// ProjectRoleIDs lists the projects the request user holds a role on.
func ProjectRoleIDs(c *gin.Context) ([]uint, error) {
	x, ok := FromContext(c)
	if !ok {
		return nil, nil
	}
	roles, err := x.ProjectRoles()
	if err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(roles))
	for id := range roles {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
