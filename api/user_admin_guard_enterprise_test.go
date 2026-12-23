//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// adminGuardFixture adds to the RBAC fixture a user manager (a custom role
// with users:read/write/delete, not a full admin), an Administrator who is
// not an Owner, and a plain member.
type adminGuardFixture struct {
	*rbacFixture
	manager, admin, member *models.User
}

func setupAdminGuardFixture(t *testing.T) *adminGuardFixture {
	t.Helper()
	f := &adminGuardFixture{rbacFixture: setupRBACFixture(t)}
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
	f.manager = newUser("manager@tyk.io")
	f.admin = newUser("admin@tyk.io")
	f.member = newUser("member2@tyk.io")

	w := f.do("POST", "/api/v1/rbac/roles", RoleInput{
		Name: "User manager", Permissions: []string{"users:read", "users:write", "users:delete"},
	}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", f.manager.ID, uintFromString(t, role.Data.ID))
	f.bind(t, "user", f.admin.ID, f.roles[models.SystemRoleAdministrator])
	f.bind(t, "user", f.member.ID, f.roles[models.SystemRoleViewer])
	return f
}

func (f *adminGuardFixture) reload(t *testing.T, u *models.User) *models.User {
	t.Helper()
	fresh, err := f.api.service.GetUserByID(u.ID)
	require.NoError(t, err)
	return fresh
}

func userPatch(attrs map[string]any) map[string]any {
	return map[string]any{"data": map[string]any{"type": "users", "attributes": attrs}}
}

// E-H1: users:write is not full admin. A user manager cannot grant or remove
// is_admin, nor take over or lock out an Administrator or Owner account.
func TestUserAdminGuard_UsersWriteIsNotFullAdmin(t *testing.T) {
	f := setupAdminGuardFixture(t)

	assertFullAdminRequired := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		var eb authz.ErrorBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb), w.Body.String())
		require.NotEmpty(t, eb.Errors)
		assert.Equal(t, authz.CodePermissionDenied, eb.Errors[0].Code)
		assert.Contains(t, eb.Errors[0].Detail, "full administrator")
	}

	t.Run("create with is_admin", func(t *testing.T) {
		w := f.do("POST", "/api/v1/users", userPatch(map[string]any{
			"email": "made-admin@tyk.io", "name": "Made", "password": "Sup3r-secret-pw!", "is_admin": true,
		}), f.manager)
		assertFullAdminRequired(t, w)
		var n int64
		require.NoError(t, f.api.service.DB.Model(&models.User{}).Where("email = ?", "made-admin@tyk.io").Count(&n).Error)
		assert.Zero(t, n, "no user is created")
	})

	t.Run("PATCH is_admin true on a member", func(t *testing.T) {
		w := f.do("PATCH", fmt.Sprintf("/api/v1/users/%d", f.member.ID), userPatch(map[string]any{"is_admin": true}), f.manager)
		assertFullAdminRequired(t, w)
		assert.False(t, f.reload(t, f.member).IsAdmin)
	})

	for name, target := range map[string]func() *models.User{
		"Administrator": func() *models.User { return f.admin },
		"Owner":         func() *models.User { return f.owner },
	} {
		t.Run(name, func(t *testing.T) {
			u := target()
			before := f.reload(t, u)
			path := fmt.Sprintf("/api/v1/users/%d", u.ID)
			for _, req := range []struct {
				method, path string
				body         any
			}{
				{"PATCH", path, userPatch(map[string]any{"is_admin": false})},
				{"PATCH", path, userPatch(map[string]any{"name": "Renamed"})},
				{"POST", path + "/password", passwordBody("N3w-secret-pw!")},
				{"POST", path + "/disable", nil},
				{"POST", path + "/roll-api-key", nil},
				{"DELETE", path + "/api-key", nil},
				{"DELETE", path, nil},
			} {
				// Status only: for an Owner's password the service's own
				// Owner rule may answer first, also with 403.
				w := f.do(req.method, req.path, req.body, f.manager)
				assert.Equal(t, http.StatusForbidden, w.Code, "%s %s: %s", req.method, req.path, w.Body.String())
			}
			after := f.reload(t, u)
			assert.True(t, after.IsAdmin, "still an administrator")
			assert.False(t, after.Disabled)
			assert.Equal(t, before.Name, after.Name)
			assert.Equal(t, before.Password, after.Password)
			assert.Equal(t, before.APIKey, after.APIKey, "key neither rolled nor revoked")
		})
	}

	// The guard is about administrator accounts: a plain member is still
	// the user manager's to manage.
	t.Run("member is still manageable", func(t *testing.T) {
		path := fmt.Sprintf("/api/v1/users/%d", f.member.ID)
		w := f.do("PATCH", path, userPatch(map[string]any{"name": "Member Renamed", "is_admin": false}), f.manager)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = f.do("POST", path+"/roll-api-key", nil, f.manager)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = f.do("POST", path+"/password", passwordBody("N3w-secret-pw!"), f.manager)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = f.do("POST", path+"/disable", nil, f.manager)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
}

// A full admin still manages administrators, and the Owner rules hold on
// the API path: SetFullAdmin gets the real caller, so an Administrator who
// is not an Owner cannot demote an Owner (with the nil actor it used to
// pass as the trusted system), an Owner can, and the last Owner stays.
func TestUserAdminGuard_FullAdminAndOwnerRules(t *testing.T) {
	f := setupAdminGuardFixture(t)

	// Administrator promotes a member and manages that new administrator.
	memberPath := fmt.Sprintf("/api/v1/users/%d", f.member.ID)
	w := f.do("PATCH", memberPath, userPatch(map[string]any{"is_admin": true}), f.admin)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.True(t, f.reload(t, f.member).IsAdmin)
	for _, req := range []struct{ method, path string }{
		{"POST", memberPath + "/roll-api-key"},
		{"DELETE", memberPath + "/api-key"},
		{"POST", memberPath + "/disable"},
		{"POST", memberPath + "/enable"},
	} {
		w := f.do(req.method, req.path, nil, f.admin)
		assert.Equal(t, http.StatusOK, w.Code, "%s %s: %s", req.method, req.path, w.Body.String())
	}
	w = f.do("POST", memberPath+"/password", passwordBody("N3w-secret-pw!"), f.admin)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = f.do("POST", "/api/v1/users", userPatch(map[string]any{
		"email": "made-admin@tyk.io", "name": "Made", "password": "Sup3r-secret-pw!", "is_admin": true,
	}), f.admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Administrator cannot demote an Owner. A second Owner keeps the
	// last-Owner rule out of the way, so only the actor check refuses.
	owner2 := models.NewUser()
	owner2.Email = "owner2@tyk.io"
	owner2.Name = "Owner 2"
	owner2.Password = "hash"
	owner2.EmailVerified = true
	require.NoError(t, owner2.Create(f.api.service.DB))
	f.bind(t, "user", owner2.ID, f.roles[models.SystemRoleOwner])
	owner2Path := fmt.Sprintf("/api/v1/users/%d", owner2.ID)
	w = f.do("PATCH", owner2Path, userPatch(map[string]any{"is_admin": false}), f.admin)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Owner")
	assert.True(t, f.reload(t, owner2).IsAdmin, "the Owner keeps full admin")

	// The Owner demotes the Administrator.
	adminPath := fmt.Sprintf("/api/v1/users/%d", f.admin.ID)
	w = f.do("PATCH", adminPath, userPatch(map[string]any{"is_admin": false}), f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, f.reload(t, f.admin).IsAdmin)

	// An Owner demotes another Owner; the last Owner cannot demote themself.
	w = f.do("PATCH", owner2Path, userPatch(map[string]any{"is_admin": false}), f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, f.reload(t, owner2).IsAdmin)
	ownerPath := fmt.Sprintf("/api/v1/users/%d", f.owner.ID)
	w = f.do("PATCH", ownerPath, userPatch(map[string]any{"is_admin": false}), f.owner)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.True(t, f.reload(t, f.owner).IsAdmin)
}

// A budget can refuse all of a user's requests on the Microgateways, so a user
// manager cannot set or remove one of an Administrator or Owner.
func TestUserAdminGuard_IdentityBudgets(t *testing.T) {
	f := setupAdminGuardFixture(t)
	path := func(u *models.User) string { return fmt.Sprintf("/api/v1/identity-budgets/user/%d", u.ID) }
	zero := map[string]any{"amount": 0}
	budgets := func() (n int64) {
		require.NoError(t, f.api.service.DB.Model(&models.IdentityBudget{}).Count(&n).Error)
		return n
	}
	for _, target := range []*models.User{f.admin, f.owner} {
		assert.Equal(t, http.StatusForbidden, f.do("PUT", path(target), zero, f.manager).Code)
		assert.Zero(t, budgets())
		require.Equal(t, http.StatusOK, f.do("PUT", path(target), zero, f.admin).Code)
		assert.Equal(t, http.StatusForbidden, f.do("DELETE", path(target), nil, f.manager).Code)
		assert.EqualValues(t, 1, budgets())
		require.Equal(t, http.StatusNoContent, f.do("DELETE", path(target), nil, f.admin).Code)
	}
	assert.Equal(t, http.StatusOK, f.do("PUT", path(f.member), zero, f.manager).Code)
	assert.Equal(t, http.StatusNoContent, f.do("DELETE", path(f.member), nil, f.manager).Code)

	// A user that cannot be read may be an administrator: not let through.
	// Called directly, as the sign-in reads the users table too (.417).
	guard := func(id uint) (bool, int) {
		rr := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rr)
		c.Request = httptest.NewRequest(http.MethodDelete, "/", nil)
		c.Params = gin.Params{{Key: "scope", Value: models.IdentityBudgetUser}, {Key: "key", Value: fmt.Sprintf("/%d", id)}}
		return f.api.mayBudgetIdentity(c), rr.Code
	}
	ok, _ := guard(999999)
	assert.True(t, ok, "an unknown user's budget can be removed")
	require.NoError(t, f.api.service.DB.Callback().Query().Before("gorm:query").Register("test:users_unreadable", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(errors.New("connection reset"))
		}
	}))
	ok, code := guard(f.admin.ID)
	assert.False(t, ok)
	assert.Equal(t, http.StatusInternalServerError, code)
}
