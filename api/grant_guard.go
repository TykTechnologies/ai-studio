package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

// requireFullAdmin refuses the request unless the caller is a full
// administrator (Owner or Administrator: the wildcard). users:write alone
// must not make someone a full admin: setting is_admin binds Administrator,
// and setting the password, disabling, or rolling or revoking the API key of
// an administrator account takes it over or locks it out. Writes the 403 and
// returns false when refused.
func requireFullAdmin(c *gin.Context) bool {
	if authz.Can(c, authz.FullAdmin) {
		return true
	}
	c.JSON(http.StatusForbidden, authz.Denied(authz.FullAdmin))
	return false
}

// roleGrant is a role a request would grant, in the scope of its binding
// (rbac.ScopeType*; empty for a global binding).
type roleGrant struct {
	role      models.Role
	scopeType string
	scopeID   string
}

// mayGrantRoles refuses the request when it would give someone a role
// beyond the caller's own grants (E-H2): a role that holds every permission
// needs a full administrator, any other role only permissions the caller
// holds itself, globally, or in the Workspace a scoped binding covers. The
// RBAC service applies the same rule to the bindings it writes; this covers
// what reaches a user through a team. Community Edition has no roles, so
// it never refuses there. Writes the 403 and returns false when refused.
func (a *API) mayGrantRoles(c *gin.Context, grants []roleGrant) bool {
	if len(grants) == 0 || !a.service.Authz().Enabled() || authz.Can(c, authz.FullAdmin) {
		return true
	}
	for _, g := range grants {
		if g.role.IsWildcard() {
			c.JSON(http.StatusForbidden, authz.Denied(authz.FullAdmin))
			return false
		}
		if g.scopeType == rbac.ScopeTypeWorkspace {
			wsID, _ := rbac.ParseWorkspaceScopeID(g.scopeID)
			for _, raw := range authz.NewScopedSetFromStrings(g.role.Permissions).List() {
				if p := authz.Permission(raw); !authz.CanIn(c, wsID, p) {
					c.JSON(http.StatusForbidden, authz.Denied(p))
					return false
				}
			}
			continue
		}
		for _, raw := range g.role.Permissions {
			p, err := authz.ParseStored(raw)
			if err != nil || !authz.Can(c, p) {
				c.JSON(http.StatusForbidden, authz.Denied(authz.Permission(raw)))
				return false
			}
		}
	}
	return true
}

// mayJoinGroups refuses the request when it would add a user to a team
// whose roles exceed the caller's grants (mayGrantRoles). groupIDs are the
// teams being joined; teams the user is already in grant nothing new.
func (a *API) mayJoinGroups(c *gin.Context, groupIDs []uint) bool {
	if len(groupIDs) == 0 || !a.service.Authz().Enabled() || authz.Can(c, authz.FullAdmin) {
		return true
	}
	var bindings []models.RoleBinding
	if err := a.service.DB.WithContext(c.Request.Context()).Preload("Role").
		Where("subject_type = ? AND subject_id IN ?", models.RoleBindingSubjectGroup, groupIDs).
		Find(&bindings).Error; err != nil {
		helpers.SendErrorResponse(c, err)
		return false
	}
	grants := make([]roleGrant, 0, len(bindings))
	for _, b := range bindings {
		if b.Role == nil {
			continue
		}
		grants = append(grants, roleGrant{role: *b.Role, scopeType: b.ScopeType, scopeID: b.ScopeID})
	}
	return a.mayGrantRoles(c, grants)
}

// newIDs returns the ids in want that are not in have.
func newIDs(have, want []uint) []uint {
	held := make(map[uint]bool, len(have))
	for _, id := range have {
		held[id] = true
	}
	var out []uint
	for _, id := range want {
		if !held[id] {
			out = append(out, id)
		}
	}
	return out
}

// mayAddUserRoles refuses the request when the global roles it would add to
// userID (desired minus the user's current global bindings) exceed the
// caller's grants (mayGrantRoles). Unknown role ids are left to the caller's
// own validation.
func (a *API) mayAddUserRoles(c *gin.Context, userID uint, desired []uint) bool {
	if len(desired) == 0 || !a.service.Authz().Enabled() || authz.Can(c, authz.FullAdmin) {
		return true
	}
	db := a.service.DB.WithContext(c.Request.Context())
	var held []uint
	if userID != 0 {
		var bindings []models.RoleBinding
		if err := db.Where("subject_type = ? AND subject_id = ?", models.RoleBindingSubjectUser, userID).Find(&bindings).Error; err != nil {
			helpers.SendErrorResponse(c, err)
			return false
		}
		for _, b := range bindings {
			if rbac.IsGlobalBinding(b.ScopeType, b.ScopeID) {
				held = append(held, b.RoleID)
			}
		}
	}
	adding := newIDs(held, desired)
	if len(adding) == 0 {
		return true
	}
	var roles []models.Role
	if err := db.Where("id IN ?", adding).Find(&roles).Error; err != nil {
		helpers.SendErrorResponse(c, err)
		return false
	}
	grants := make([]roleGrant, len(roles))
	for i, r := range roles {
		grants[i] = roleGrant{role: r}
	}
	return a.mayGrantRoles(c, grants)
}

// mayLeaveGroup refuses the request when it would take a full administrator
// out of a team that binds a wildcard role globally: that demotes them,
// which only a full administrator may do (E-H1, as is_admin on PATCH
// /users/:id). userIDs are the members leaving (every member when the team
// is deleted). The Owner role is bound to users directly, so no team change
// removes the last Owner. Writes the 403 and returns false when refused.
func (a *API) mayLeaveGroup(c *gin.Context, groupID uint, userIDs []uint) bool {
	if len(userIDs) == 0 || !a.service.Authz().Enabled() || authz.Can(c, authz.FullAdmin) {
		return true
	}
	db := a.service.DB.WithContext(c.Request.Context())
	var bindings []models.RoleBinding
	if err := db.Preload("Role").
		Where("subject_type = ? AND subject_id = ?", models.RoleBindingSubjectGroup, groupID).
		Find(&bindings).Error; err != nil {
		helpers.SendErrorResponse(c, err)
		return false
	}
	grantsFullAdmin := false
	for _, b := range bindings {
		if b.Role != nil && b.Role.IsWildcard() && rbac.IsGlobalBinding(b.ScopeType, b.ScopeID) {
			grantsFullAdmin = true
			break
		}
	}
	if !grantsFullAdmin {
		return true
	}
	var admins int64
	if err := db.Model(&models.User{}).Where("id IN ? AND is_admin = ?", userIDs, true).Count(&admins).Error; err != nil {
		helpers.SendErrorResponse(c, err)
		return false
	}
	if admins > 0 {
		c.JSON(http.StatusForbidden, authz.Denied(authz.FullAdmin))
		return false
	}
	return true
}

// groupMemberIDs returns the ids of the team's members.
func (a *API) groupMemberIDs(c *gin.Context, groupID uint) ([]uint, error) {
	var ids []uint
	err := a.service.DB.WithContext(c.Request.Context()).Table("user_groups").
		Where("group_id = ?", groupID).Pluck("user_id", &ids).Error
	return ids, err
}
