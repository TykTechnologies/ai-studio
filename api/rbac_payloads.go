package api

import (
	"context"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"sort"
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Helpers that finish user and group payloads for the caller: mask API keys
// the caller may not see, attach the roles a subject holds, and reconcile
// role assignments sent alongside a user.

// callerPermissions returns the caller's effective permission list for
// handing to plugins; ["*"] for full administrators, empty when unknown.
func callerPermissions(c *gin.Context) []string {
	set, err := authz.Permissions(c)
	if err != nil {
		return []string{}
	}
	return set.List()
}

// pluginRPCMetadata is the PortalUserContext metadata handed to a plugin on
// an RPC call: its own permission key, so the SDK's Can() can resolve
// plugin-relative permissions.
func pluginRPCMetadata(plugin *models.Plugin) map[string]string {
	md := make(map[string]string)
	if plugin != nil && plugin.HasAdminSurface() {
		md[plugin_sdk.MetadataPluginPermissionKey] = plugin.PermissionKey()
	}
	return md
}

// pluginCallerPermissions is callerPermissions plus the caller's grants on
// the plugin's own resources spelled out, so the plugin never needs to know
// the umbrella rule (plugins:execute implies every per-plugin permission):
// it can simply check for "plugin:<key>:write" or "plugin:<key>:assets:read".
func pluginCallerPermissions(c *gin.Context, plugin *models.Plugin) []string {
	set, err := authz.Permissions(c)
	if err != nil {
		return []string{}
	}
	out := set.List()
	if set.IsFullAdmin() || plugin == nil {
		return out
	}
	seen := make(map[string]bool, len(out))
	for _, p := range out {
		seen[p] = true
	}
	for _, r := range authz.PluginResources(plugin.PermissionKey()) {
		for _, act := range r.Actions {
			p := authz.P(r.Key, act)
			if !seen[string(p)] && set.Has(p) {
				seen[string(p)] = true
				out = append(out, string(p))
			}
		}
	}
	sort.Strings(out)
	return out
}

// apiKeyHint is the part of an API key user payloads show: its last four
// characters. A key is shown whole only in the response that issues it
// (user create, key roll), to whoever issued it (.45).
func apiKeyHint(key string) string {
	if n := len(key); n > 4 {
		return key[n-4:]
	}
	return key
}

// finishUsers attaches roles to serialised users (serializeUser never
// carries an API key, only its hint).
func (a *API) finishUsers(c *gin.Context, users []UserResponse) []UserResponse {
	ids := make([]uint, 0, len(users))
	for i := range users {
		id, _ := strconv.ParseUint(users[i].ID, 10, 64)
		ids = append(ids, uint(id))
		for j := range users[i].Attributes.Groups {
			a.finishGroupRoles(c, &users[i].Attributes.Groups[j])
		}
	}
	if svc := a.service.Authz(); svc.Enabled() {
		if byUser, err := svc.RolesForSubjects(c.Request.Context(), models.RoleBindingSubjectUser, ids); err == nil {
			hostRoles := a.hostManagedRoles(c, ids)
			for i := range users {
				users[i].Attributes.Roles = roleSummaries(byUser[ids[i]])
				for j := range users[i].Attributes.Roles {
					users[i].Attributes.Roles[j].Via = "direct"
					if hostRoles[ids[i]][users[i].Attributes.Roles[j].ID] {
						users[i].Attributes.Roles[j].Via = "host"
					}
				}
			}
		}
		a.attachTeamRoles(c, users, ids)
	}
	return users
}

// hostManagedRoles returns, per user, the roles the host application
// assigns them (bindings with source "host"), in one query.
func (a *API) hostManagedRoles(c *gin.Context, userIDs []uint) map[uint]map[uint]bool {
	out := map[uint]map[uint]bool{}
	if len(userIDs) == 0 {
		return out
	}
	var rows []struct {
		SubjectID uint
		RoleID    uint
	}
	if err := a.service.DB.WithContext(c.Request.Context()).Model(&models.RoleBinding{}).Select("subject_id, role_id").
		Where("subject_type = ? AND subject_id IN ? AND source = ? AND "+rbac.GlobalBindingSQL(""), models.RoleBindingSubjectUser, userIDs, models.RoleBindingSourceHost).
		Scan(&rows).Error; err != nil {
		logger.Warnf("users: host-managed roles not marked, lookup failed: %v", err)
		return out
	}
	for _, r := range rows {
		if out[r.SubjectID] == nil {
			out[r.SubjectID] = map[uint]bool{}
		}
		out[r.SubjectID][r.RoleID] = true
	}
	return out
}

// userGroupRow is one user→team membership from the join table.
type userGroupRow struct {
	UserID  uint
	GroupID uint
}

// attachTeamRoles folds the roles bound to each user's teams into the users'
// role lists, so the list shows effective roles rather than direct bindings
// only. Three queries cover every user: the memberships, the team bindings
// and the team names. A role already held directly is left as is.
func (a *API) attachTeamRoles(c *gin.Context, users []UserResponse, ids []uint) {
	if len(ids) == 0 {
		return
	}
	ctx := c.Request.Context()
	var memberships []userGroupRow
	if err := a.service.DB.WithContext(ctx).Table("user_groups").
		Where("user_id IN ?", ids).Order("group_id ASC").Find(&memberships).Error; err != nil {
		logger.Warnf("users list: team roles omitted, membership lookup failed: %v", err)
		return
	}
	if len(memberships) == 0 {
		return
	}
	groupsOf := make(map[uint][]uint, len(ids))
	seenGroup := map[uint]bool{}
	groupIDs := make([]uint, 0)
	for _, m := range memberships {
		groupsOf[m.UserID] = append(groupsOf[m.UserID], m.GroupID)
		if !seenGroup[m.GroupID] {
			seenGroup[m.GroupID] = true
			groupIDs = append(groupIDs, m.GroupID)
		}
	}
	byGroup, err := a.service.Authz().RolesForSubjects(ctx, models.RoleBindingSubjectGroup, groupIDs)
	if err != nil {
		logger.Warnf("users list: team roles omitted, role lookup failed: %v", err)
		return
	}
	if len(byGroup) == 0 {
		return
	}
	var groups []models.Group
	names := make(map[uint]string, len(groupIDs))
	if err := a.service.DB.WithContext(ctx).Select("id", "name").Where("id IN ?", groupIDs).Find(&groups).Error; err != nil {
		logger.Warnf("users list: team names omitted, group lookup failed: %v", err)
	} else {
		for _, g := range groups {
			names[g.ID] = g.Name
		}
	}
	for i := range users {
		held := make(map[uint]bool, len(users[i].Attributes.Roles))
		for _, r := range users[i].Attributes.Roles {
			held[r.ID] = true
		}
		for _, gid := range groupsOf[ids[i]] {
			for j := range byGroup[gid] {
				role := &byGroup[gid][j]
				if held[role.ID] {
					continue
				}
				held[role.ID] = true
				summary := roleSummaryOf(role)
				summary.Via = "group"
				summary.GroupID = gid
				summary.GroupName = names[gid]
				users[i].Attributes.Roles = append(users[i].Attributes.Roles, *summary)
			}
		}
	}
}

func (a *API) finishUser(c *gin.Context, user UserResponse) UserResponse {
	return a.finishUsers(c, []UserResponse{user})[0]
}

// finishGroup finishes a group payload: its embedded users and its roles.
func (a *API) finishGroup(c *gin.Context, group GroupResponse) GroupResponse {
	if len(group.Attributes.Users) > 0 {
		group.Attributes.Users = a.finishUsers(c, group.Attributes.Users)
	}
	if id, err := strconv.ParseUint(group.ID, 10, 64); err == nil {
		if owners, err := a.service.GroupOwnerIDs(uint(id)); err == nil {
			group.Attributes.OwnerIDs = owners
		}
	}
	a.finishGroupRoles(c, &group)
	return group
}

func (a *API) finishGroupRoles(c *gin.Context, group *GroupResponse) {
	a.attachGroupRoles(c.Request.Context(), group)
}

// attachGroupRoles sets the roles bound to the group (when RBAC is on).
func (a *API) attachGroupRoles(ctx context.Context, group *GroupResponse) {
	svc := a.service.Authz()
	if !svc.Enabled() {
		return
	}
	id, _ := strconv.ParseUint(group.ID, 10, 64)
	if byGroup, err := svc.RolesForSubjects(ctx, models.RoleBindingSubjectGroup, []uint{uint(id)}); err == nil {
		group.Attributes.Roles = roleSummaries(byGroup[uint(id)])
	}
}

// finishGroupList attaches roles to the group list rows.
func (a *API) finishGroupList(c *gin.Context, groups []GroupListResponse) []GroupListResponse {
	svc := a.service.Authz()
	if !svc.Enabled() || len(groups) == 0 {
		return groups
	}
	ids := make([]uint, 0, len(groups))
	for i := range groups {
		id, _ := strconv.ParseUint(groups[i].ID, 10, 64)
		ids = append(ids, uint(id))
	}
	if byGroup, err := svc.RolesForSubjects(c.Request.Context(), models.RoleBindingSubjectGroup, ids); err == nil {
		for i := range groups {
			groups[i].Attributes.Roles = roleSummaries(byGroup[ids[i]])
		}
	}
	return groups
}

func roleSummaries(roles []models.Role) []rbac.RoleSummary {
	if len(roles) == 0 {
		return nil
	}
	out := make([]rbac.RoleSummary, 0, len(roles))
	for i := range roles {
		out = append(out, *roleSummaryOf(&roles[i]))
	}
	return out
}

// roleIDsInput is the optional role assignment carried on a user payload.
// It is bound separately from UserInput so the shared input struct (and
// every test that spells it out) stays untouched. nil means "unchanged".
type roleIDsInput struct {
	Data struct {
		Attributes struct {
			RoleIDs *[]uint `json:"role_ids"`
		} `json:"attributes"`
	} `json:"data"`
}

func bindRoleIDs(c *gin.Context) *[]uint {
	var in roleIDsInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		return nil
	}
	return in.Data.Attributes.RoleIDs
}

// reconcileUserRoles makes the user's direct role bindings equal to desired.
// It requires roles:write and applies the Owner rules through the service.
// Returns false after writing an error response.
func (a *API) reconcileUserRoles(c *gin.Context, userID uint, desired []uint) bool {
	svc := a.service.Authz()
	if !svc.Enabled() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired(rbac.ErrEnterpriseFeature.Error()))
		return false
	}
	ctx := c.Request.Context()
	current, err := svc.ListBindings(ctx, rbac.BindingFilter{SubjectType: models.RoleBindingSubjectUser, SubjectID: userID})
	if err != nil {
		rbacErrorResponse(c, err)
		return false
	}
	want := map[uint]bool{}
	for _, id := range desired {
		want[id] = true
	}
	have := map[uint]uint{} // roleID -> bindingID
	hostManaged := map[uint]bool{}
	for _, b := range current {
		if !rbac.IsGlobalBinding(b.ScopeType, b.ScopeID) {
			continue
		}
		if b.Source == models.RoleBindingSourceHost {
			// The host application keeps these; leave them whatever the
			// form says (the UI shows them read-only).
			hostManaged[b.RoleID] = true
			continue
		}
		have[b.RoleID] = b.ID
	}
	for roleID := range hostManaged {
		delete(want, roleID)
	}
	changed := false
	for roleID := range want {
		if _, ok := have[roleID]; !ok {
			changed = true
		}
	}
	for roleID := range have {
		if !want[roleID] {
			changed = true
		}
	}
	if !changed {
		return true
	}
	if !authz.Can(c, authz.Write("roles")) {
		c.JSON(http.StatusForbidden, authz.Denied(authz.Write("roles")))
		return false
	}
	if !a.mayAddUserRoles(c, userID, desired) {
		return false
	}
	actor, _ := auth.UserFromContext(c)
	// One transaction under the licence seat guard: a role is an admin seat.
	err = a.service.EntitlementsService().GuardUserChange(a.service.DB, func(tx *gorm.DB) error {
		ctx := rbac.WithTx(ctx, tx)
		for roleID, bindingID := range have {
			if want[roleID] {
				continue
			}
			if err := svc.DeleteBinding(ctx, actor, bindingID); err != nil && !errors.Is(err, rbac.ErrNotFound) {
				return err
			}
		}
		for roleID := range want {
			if _, ok := have[roleID]; ok {
				continue
			}
			_, err := svc.CreateBinding(ctx, actor, rbac.BindingInput{
				Subject: rbac.Subject{Type: models.RoleBindingSubjectUser, ID: userID},
				RoleID:  roleID,
			})
			if err != nil && !errors.Is(err, rbac.ErrDuplicateBinding) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		rbacErrorResponse(c, err)
		return false
	}
	return true
}
