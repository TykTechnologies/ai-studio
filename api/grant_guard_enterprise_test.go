//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// grantGuardFixture adds to the RBAC fixture a team manager (groups:read,
// groups:write, users:read), a user manager (users:read/write, groups:read)
// and three teams: one bound to Administrator, one to a role with
// llms:write, and one to a role with only groups:read.
type grantGuardFixture struct {
	*rbacFixture
	teamMgr, userMgr, member     *models.User
	adminTeam, llmTeam, readTeam uint
	llmRole                      uint
}

func setupGrantGuardFixture(t *testing.T) *grantGuardFixture {
	t.Helper()
	f := &grantGuardFixture{rbacFixture: setupRBACFixture(t)}
	db := f.api.service.DB
	newUser := func(email string) *models.User {
		u := models.NewUser()
		u.Email = email
		u.Name = email
		u.Password = "hash"
		u.EmailVerified = true
		require.NoError(t, u.Create(db))
		return u
	}
	newRole := func(name string, perms ...string) uint {
		w := f.do("POST", "/api/v1/rbac/roles", RoleInput{Name: name, Permissions: perms}, f.owner)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var role struct{ Data RoleResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
		return uintFromString(t, role.Data.ID)
	}
	newTeam := func(name string, roleID uint) uint {
		g := &models.Group{Name: name}
		require.NoError(t, db.Create(g).Error)
		f.bind(t, "group", g.ID, roleID)
		return g.ID
	}

	f.teamMgr = newUser("teammgr@tyk.io")
	f.userMgr = newUser("usermgr@tyk.io")
	f.member = newUser("member3@tyk.io")
	f.bind(t, "user", f.teamMgr.ID, newRole("Team manager", "groups:read", "groups:write", "users:read"))
	f.bind(t, "user", f.userMgr.ID, newRole("User manager", "users:read", "users:write", "groups:read"))
	f.llmRole = newRole("LLM writer", "llms:read", "llms:write")
	f.adminTeam = newTeam("Admins", f.roles[models.SystemRoleAdministrator])
	f.llmTeam = newTeam("LLM writers", f.llmRole)
	f.readTeam = newTeam("Team readers", newRole("Team reader", "groups:read"))
	return f
}

func (f *grantGuardFixture) inTeam(t *testing.T, userID, groupID uint) bool {
	t.Helper()
	var n int64
	require.NoError(t, f.api.service.DB.Table("user_groups").
		Where("user_id = ? AND group_id = ?", userID, groupID).Count(&n).Error)
	return n > 0
}

func assertDenied(t *testing.T, w *httptest.ResponseRecorder, detail string) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	var eb authz.ErrorBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb), w.Body.String())
	require.NotEmpty(t, eb.Errors)
	assert.Equal(t, authz.CodePermissionDenied, eb.Errors[0].Code)
	assert.Contains(t, eb.Errors[0].Detail, detail)
}

func joinBody(userID uint) map[string]any {
	return map[string]any{"data": map[string]any{"type": "users", "id": fmt.Sprint(userID)}}
}

func membersBody(ids ...uint) map[string]any {
	return map[string]any{"data": map[string]any{"type": "groups", "attributes": map[string]any{"members": ids}}}
}

// E-H2: groups:write lets a caller manage team membership, but not add
// anyone, itself included, to a team whose roles exceed its own grants.
func TestGrantGuard_TeamMembership(t *testing.T) {
	f := setupGrantGuardFixture(t)

	t.Run("self into an Administrator team", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), joinBody(f.teamMgr.ID), f.teamMgr)
		assertDenied(t, w, "full administrator")
		assert.False(t, f.inTeam(t, f.teamMgr.ID, f.adminTeam))
	})

	t.Run("another user into a team with permissions the caller lacks", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.llmTeam), joinBody(f.member.ID), f.teamMgr)
		assertDenied(t, w, "llms:")
		assert.False(t, f.inTeam(t, f.member.ID, f.llmTeam))
	})

	t.Run("replacing members adds a new one beyond the caller's grants", func(t *testing.T) {
		w := f.do("PUT", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), membersBody(f.member.ID), f.teamMgr)
		assertDenied(t, w, "full administrator")
		assert.False(t, f.inTeam(t, f.member.ID, f.adminTeam))
	})

	t.Run("editing the team adds a member beyond the caller's grants", func(t *testing.T) {
		w := f.do("PATCH", fmt.Sprintf("/api/v1/groups/%d", f.adminTeam), membersBody(f.teamMgr.ID), f.teamMgr)
		assertDenied(t, w, "full administrator")
		assert.False(t, f.inTeam(t, f.teamMgr.ID, f.adminTeam))
		w = f.do("PATCH", fmt.Sprintf("/api/v1/groups/%d", f.llmTeam), membersBody(f.member.ID), f.teamMgr)
		assertDenied(t, w, "llms:")
		assert.False(t, f.inTeam(t, f.member.ID, f.llmTeam))
	})

	t.Run("within the caller's grants", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.readTeam), joinBody(f.member.ID), f.teamMgr)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.True(t, f.inTeam(t, f.member.ID, f.readTeam))
	})

	t.Run("removing members grants nothing", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.llmTeam), joinBody(f.member.ID), f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		w = f.do("PUT", fmt.Sprintf("/api/v1/groups/%d/users", f.llmTeam), membersBody(), f.teamMgr)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.False(t, f.inTeam(t, f.member.ID, f.llmTeam))
	})

	t.Run("full admin unaffected", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), joinBody(f.member.ID), f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.True(t, f.inTeam(t, f.member.ID, f.adminTeam))
	})
}

// E-H2: users:write may set a user's teams and roles, but not beyond the
// caller's own grants, and a refusal writes nothing.
func TestGrantGuard_UserGroupsAndRoles(t *testing.T) {
	f := setupGrantGuardFixture(t)
	path := fmt.Sprintf("/api/v1/users/%d", f.member.ID)

	t.Run("PATCH groups into an Administrator team", func(t *testing.T) {
		w := f.do("PATCH", path, userPatch(map[string]any{"name": "Renamed", "groups": []uint{f.adminTeam}}), f.userMgr)
		assertDenied(t, w, "full administrator")
		assert.False(t, f.inTeam(t, f.member.ID, f.adminTeam))
		fresh, err := f.api.service.GetUserByID(f.member.ID)
		require.NoError(t, err)
		assert.NotEqual(t, "Renamed", fresh.Name)
	})

	t.Run("PATCH groups into a team with permissions the caller lacks", func(t *testing.T) {
		w := f.do("PATCH", path, userPatch(map[string]any{"groups": []uint{f.llmTeam}}), f.userMgr)
		assertDenied(t, w, "llms:")
		assert.False(t, f.inTeam(t, f.member.ID, f.llmTeam))
	})

	t.Run("PATCH role_ids beyond the caller's grants", func(t *testing.T) {
		// Refused for the role, before the roles:write check and before
		// the user is written.
		w := f.do("PATCH", path, userPatch(map[string]any{"name": "Renamed", "role_ids": []uint{f.llmRole}}), f.userMgr)
		assertDenied(t, w, "llms:")
		fresh, err := f.api.service.GetUserByID(f.member.ID)
		require.NoError(t, err)
		assert.NotEqual(t, "Renamed", fresh.Name)
	})

	t.Run("PATCH groups within the caller's grants", func(t *testing.T) {
		w := f.do("PATCH", path, userPatch(map[string]any{"groups": []uint{f.readTeam}}), f.userMgr)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.True(t, f.inTeam(t, f.member.ID, f.readTeam))
	})

	t.Run("create a user in an Administrator team", func(t *testing.T) {
		w := f.do("POST", "/api/v1/users", userPatch(map[string]any{
			"email": "new-admin-team@tyk.io", "name": "New", "password": "S0me-long-passw0rd!",
			"groups": []uint{f.adminTeam},
		}), f.userMgr)
		assertDenied(t, w, "full administrator")
		_, err := f.api.service.GetUserByEmail("new-admin-team@tyk.io")
		assert.Error(t, err)
	})

	t.Run("full admin unaffected", func(t *testing.T) {
		w := f.do("PATCH", path, userPatch(map[string]any{"groups": []uint{f.adminTeam, f.llmTeam}, "role_ids": []uint{f.llmRole}}), f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.True(t, f.inTeam(t, f.member.ID, f.adminTeam))
		assert.True(t, f.inTeam(t, f.member.ID, f.llmTeam))
	})
}

// Editing a team's members keeps users.is_admin in step with the team's
// roles, as the other membership routes do: A1's administrator-account guard
// reads it. Through the service, since resolving a user's grants (as an API
// response may) also repairs the flag.
func TestGrantGuard_TeamEditSyncsAdminFlag(t *testing.T) {
	f := setupGrantGuardFixture(t)
	svc := f.api.service
	isAdmin := func() bool {
		t.Helper()
		var flag bool
		require.NoError(t, svc.DB.Model(&models.User{}).Where("id = ?", f.member.ID).Pluck("is_admin", &flag).Error)
		return flag
	}
	require.False(t, isAdmin())

	_, err := svc.UpdateGroupWithRef(f.adminTeam, models.ExternalRef{}, "Admins", []uint{f.member.ID}, nil, nil, nil)
	require.NoError(t, err)
	assert.True(t, isAdmin(), "joining the Administrator team")

	_, err = svc.UpdateGroupWithRef(f.adminTeam, models.ExternalRef{}, "Admins", []uint{}, nil, nil, nil)
	require.NoError(t, err)
	assert.False(t, isAdmin(), "leaving the Administrator team")
}
