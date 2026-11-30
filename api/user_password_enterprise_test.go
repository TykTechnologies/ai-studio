//go:build enterprise
// +build enterprise

package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-22, Enterprise: only an Owner sets or resets an Owner's password, so
// no one but the last Owner changes the last Owner's, as with disable.
func TestAdminSetPassword_OwnerRule(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	setPw := func(as *models.User, id uint) int {
		return f.do("POST", fmt.Sprintf("/api/v1/users/%d/password", id), passwordBody(newPassword), as).Code
	}
	sendReset := func(as *models.User, id uint) int {
		return f.do("POST", fmt.Sprintf("/api/v1/users/%d/password-reset", id), nil, as).Code
	}

	admin := models.NewUser()
	admin.Email = "admin2@tyk.io"
	admin.Name = "Admin Two"
	admin.Password = "hash"
	admin.EmailVerified = true
	require.NoError(t, admin.Create(db))
	f.bind(t, "user", admin.ID, f.roles[models.SystemRoleAdministrator])

	var before models.User
	require.NoError(t, db.First(&before, f.owner.ID).Error)

	// An Administrator manages other users' passwords, not the Owner's.
	assert.Equal(t, http.StatusForbidden, setPw(admin, f.owner.ID))
	assert.Equal(t, http.StatusForbidden, sendReset(admin, f.owner.ID))
	var after models.User
	require.NoError(t, db.First(&after, f.owner.ID).Error)
	assert.Equal(t, before.Password, after.Password)
	assert.Equal(t, http.StatusOK, setPw(admin, f.editor.ID))

	// A Viewer has no users:write.
	assert.Equal(t, http.StatusForbidden, setPw(f.viewer, f.editor.ID))

	// The last Owner changes their own; an Owner changes an Administrator's.
	assert.Equal(t, http.StatusOK, setPw(f.owner, f.owner.ID))
	assert.Equal(t, http.StatusOK, setPw(f.owner, admin.ID))

	// With a second Owner, either Owner may change the other's.
	f.bind(t, "user", f.editor.ID, f.roles[models.SystemRoleOwner])
	assert.Equal(t, http.StatusOK, setPw(f.editor, f.owner.ID))
}
