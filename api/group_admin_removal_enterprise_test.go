//go:build enterprise
// +build enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// E-H1 through teams: taking a full administrator out of a team that binds
// a wildcard role demotes them, so it needs a full administrator, on every
// route that removes members or deletes the team.
func TestGroupAdminRemoval_NeedsFullAdmin(t *testing.T) {
	f := setupGrantGuardFixture(t)
	db := f.api.service.DB

	w := f.do("POST", "/api/v1/rbac/roles", RoleInput{
		Name: "Team admin", Permissions: []string{"groups:read", "groups:write", "groups:delete", "users:read"},
	}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	teamAdmin := models.NewUser()
	teamAdmin.Email, teamAdmin.Name, teamAdmin.Password, teamAdmin.EmailVerified = "teamadmin@tyk.io", "Team admin", "hash", true
	require.NoError(t, teamAdmin.Create(db))
	f.bind(t, "user", teamAdmin.ID, uintFromString(t, role.Data.ID))

	// member becomes a full administrator through the Administrator team.
	w = f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), joinBody(f.member.ID), f.owner)
	require.Less(t, w.Code, 300, w.Body.String())
	w = f.do("PATCH", fmt.Sprintf("/api/v1/groups/%d", f.adminTeam),
		map[string]any{"data": map[string]any{"type": "groups", "attributes": map[string]any{"external_id": "admins"}}}, f.owner)
	require.Less(t, w.Code, 300, w.Body.String())
	isAdmin := func() bool {
		t.Helper()
		var flag bool
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", f.member.ID).Pluck("is_admin", &flag).Error)
		return flag
	}
	require.True(t, isAdmin())

	refused := []struct {
		name, method, path string
		body               any
	}{
		{"DELETE member", "DELETE", fmt.Sprintf("/api/v1/groups/%d/users/%d", f.adminTeam, f.member.ID), nil},
		{"PUT members", "PUT", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), membersBody()},
		{"PATCH members", "PATCH", fmt.Sprintf("/api/v1/groups/%d", f.adminTeam), membersBody()},
		{"DELETE team", "DELETE", fmt.Sprintf("/api/v1/groups/%d", f.adminTeam), nil},
		{"DELETE team by external id", "DELETE", "/api/v1/groups/by-external-id/admins", nil},
	}
	for _, r := range refused {
		t.Run(r.name, func(t *testing.T) {
			w := f.do(r.method, r.path, r.body, teamAdmin)
			assertDenied(t, w, "full administrator")
			assert.True(t, f.inTeam(t, f.member.ID, f.adminTeam))
			assert.True(t, isAdmin())
		})
	}

	t.Run("a team that grants no full admin", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.readTeam), joinBody(f.member.ID), f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		w = f.do("DELETE", fmt.Sprintf("/api/v1/groups/%d/users/%d", f.readTeam, f.member.ID), nil, teamAdmin)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.False(t, f.inTeam(t, f.member.ID, f.readTeam))
	})

	t.Run("full admin may", func(t *testing.T) {
		w := f.do("DELETE", fmt.Sprintf("/api/v1/groups/%d/users/%d", f.adminTeam, f.member.ID), nil, f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.False(t, f.inTeam(t, f.member.ID, f.adminTeam))
		assert.False(t, isAdmin())
	})

	t.Run("a non-admin member may leave", func(t *testing.T) {
		// Not a full administrator any more: removal demotes nobody.
		require.NoError(t, db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", f.member.ID, f.adminTeam).Error)
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", f.member.ID).Update("is_admin", false).Error)
		w := f.do("DELETE", fmt.Sprintf("/api/v1/groups/%d/users/%d", f.adminTeam, f.member.ID), nil, teamAdmin)
		require.Less(t, w.Code, 300, w.Body.String())
	})

	t.Run("the Owner keeps Owner when taken out of a team", func(t *testing.T) {
		w := f.do("POST", fmt.Sprintf("/api/v1/groups/%d/users", f.adminTeam), joinBody(f.owner.ID), f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		w = f.do("DELETE", fmt.Sprintf("/api/v1/groups/%d", f.adminTeam), nil, f.owner)
		require.Less(t, w.Code, 300, w.Body.String())
		owner, err := f.api.service.Authz().IsOwner(context.Background(), f.owner.ID)
		require.NoError(t, err)
		assert.True(t, owner)
		var flag bool
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", f.owner.ID).Pluck("is_admin", &flag).Error)
		assert.True(t, flag)
	})
}
