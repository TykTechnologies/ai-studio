package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-22: an administrator sets another user's password
// (POST /users/{id}/password) or sends them a reset email
// (POST /users/{id}/password-reset). Real auth middleware; the CSRF guard is
// off (auth config TestMode) so cookie sessions can be driven directly.

const (
	oldPassword = "Old-passw0rd!"
	newPassword = "New-passw0rd!"
)

type passwordFixture struct {
	db         *gorm.DB
	router     *gin.Engine
	mailer     *notifications.TestMailer
	superAdmin *models.User // ID 1: the Super Admin (the Owner without roles)
	admin      *models.User // a second administrator
	member     *models.User
}

func newPasswordUser(t *testing.T, db *gorm.DB, email string, isAdmin bool, mutate func(*models.User)) *models.User {
	t.Helper()
	u := models.NewUser()
	u.Email = email
	u.Name = email
	u.IsAdmin = isAdmin
	u.EmailVerified = true
	require.NoError(t, u.SetPassword(oldPassword))
	if mutate != nil {
		mutate(u)
	}
	require.NoError(t, u.Create(db))
	return u
}

func setupPasswordAPI(t *testing.T) *passwordFixture {
	t.Helper()
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	mailer := notifications.NewTestMailer()
	authService.MailService = notifications.NewMailService("test@example.com", "smtp.test.com", 587, "user", "pass", mailer, false)

	api := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)
	t.Cleanup(func() {
		if api.auditService != nil {
			api.auditService.Stop()
		}
	})

	f := &passwordFixture{db: db, router: api.router, mailer: mailer}
	f.superAdmin = newPasswordUser(t, db, "owner@tyk.io", true, nil)
	require.Equal(t, uint(models.SuperAdminID), f.superAdmin.ID)
	f.admin = newPasswordUser(t, db, "admin@tyk.io", true, nil)
	f.member = newPasswordUser(t, db, "member@tyk.io", false, nil)
	return f
}

func passwordBody(pw string) map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": map[string]interface{}{"password": pw}}}
}

func (f *passwordFixture) setPassword(t *testing.T, actorKey string, id uint, pw string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf("/api/v1/users/%d/password", id), passwordBody(pw), actorKey)
}

func (f *passwordFixture) reload(t *testing.T, id uint) *models.User {
	t.Helper()
	var u models.User
	require.NoError(t, f.db.First(&u, id).Error)
	return &u
}

// login signs in through /auth/login and returns the session cookie.
func (f *passwordFixture) login(t *testing.T, email, pw string) (int, *http.Cookie) {
	t.Helper()
	body := map[string]interface{}{"data": map[string]interface{}{"type": "login", "attributes": map[string]interface{}{"email": email, "password": pw}}}
	w := apitest.PerformRequest(f.router, "POST", "/auth/login", body)
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" && c.Value != "" {
			return w.Code, c
		}
	}
	return w.Code, nil
}

func (f *passwordFixture) withCookie(t *testing.T, method, path string, body interface{}, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var buf []byte
	if body != nil {
		buf, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func TestAdminSetPassword_UserSignsInWithTheNewPassword(t *testing.T) {
	f := setupPasswordAPI(t)

	w := f.setPassword(t, f.admin.APIKey, f.member.ID, newPassword)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), newPassword)

	code, cookie := f.login(t, f.member.Email, newPassword)
	assert.Equal(t, http.StatusOK, code)
	assert.NotNil(t, cookie, "the new password signs in")
	code, _ = f.login(t, f.member.Email, oldPassword)
	assert.Equal(t, http.StatusUnauthorized, code, "the old password no longer works")

	// The API key is not a password credential and is kept.
	assert.Equal(t, http.StatusOK, apitest.PerformAuthRequest(f.router, "GET", "/common/me?skip_entitlements=true", nil, f.member.APIKey).Code)
}

func TestAdminSetPassword_WeakPasswordChangesNothing(t *testing.T) {
	f := setupPasswordAPI(t)
	before := f.reload(t, f.member.ID).Password

	for _, pw := range []string{"qwe123", "password", "Password1", "qweASD123", ""} {
		w := f.setPassword(t, f.admin.APIKey, f.member.ID, pw)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%q: %s", pw, w.Body.String())
		assert.Contains(t, w.Body.String(), "password must", pw)
	}
	assert.Equal(t, before, f.reload(t, f.member.ID).Password)
}

func TestAdminSetPassword_EndsTheTargetsSessionAndResetToken(t *testing.T) {
	f := setupPasswordAPI(t)

	code, cookie := f.login(t, f.member.Email, oldPassword)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, cookie)
	require.Equal(t, http.StatusOK, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code)
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.member.ID).Update("reset_token", "pending-reset").Error)

	w := f.setPassword(t, f.admin.APIKey, f.member.ID, newPassword)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Equal(t, http.StatusUnauthorized, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code,
		"the target's session ends")
	u := f.reload(t, f.member.ID)
	assert.Empty(t, u.SessionToken)
	assert.Empty(t, u.ResetToken, "a pending reset link stops working")
}

func TestAdminSetPassword_OwnPasswordKeepsTheSession(t *testing.T) {
	f := setupPasswordAPI(t)

	code, cookie := f.login(t, f.admin.Email, oldPassword)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, cookie)

	w := f.withCookie(t, "POST", fmt.Sprintf("/api/v1/users/%d/password", f.admin.ID), passwordBody(newPassword), cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var fresh *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" && c.Value != "" {
			fresh = c
		}
	}
	require.NotNil(t, fresh, "a new session cookie is issued")
	assert.NotEqual(t, cookie.Value, fresh.Value)
	assert.Equal(t, http.StatusOK, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, fresh).Code, "the caller stays signed in")
	assert.Equal(t, http.StatusUnauthorized, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code, "the old session token is gone")

	code, _ = f.login(t, f.admin.Email, newPassword)
	assert.Equal(t, http.StatusOK, code)
}

func TestAdminSetPassword_Permissions(t *testing.T) {
	f := setupPasswordAPI(t)
	before := f.reload(t, f.superAdmin.ID).Password

	// Without users:write.
	for _, path := range []string{"/api/v1/users/%d/password", "/api/v1/users/%d/password-reset"} {
		w := apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf(path, f.admin.ID), passwordBody(newPassword), f.member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, path)
	}

	// Another administrator cannot change the Super Admin's password or
	// send them a reset email.
	w := f.setPassword(t, f.admin.APIKey, f.superAdmin.ID, newPassword)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "only an Owner")
	w = apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf("/api/v1/users/%d/password-reset", f.superAdmin.ID), nil, f.admin.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, before, f.reload(t, f.superAdmin.ID).Password)
	assert.Empty(t, f.mailer.GetEmails())

	// The Super Admin can change their own and another administrator's.
	assert.Equal(t, http.StatusOK, f.setPassword(t, f.superAdmin.APIKey, f.superAdmin.ID, newPassword).Code)
	assert.Equal(t, http.StatusOK, f.setPassword(t, f.superAdmin.APIKey, f.admin.ID, newPassword).Code)

	assert.Equal(t, http.StatusNotFound, f.setPassword(t, f.superAdmin.APIKey, 9999, newPassword).Code)
}

func TestAdminSetPassword_RefusedTargets(t *testing.T) {
	f := setupPasswordAPI(t)

	svc := newPasswordUser(t, f.db, "svc-1@service-account.invalid", false, func(u *models.User) {
		u.AccountType = models.AccountTypeService
		u.Password = ""
	})
	host := newPasswordUser(t, f.db, "host@tyk.io", false, func(u *models.User) {
		u.AuthSource = models.AuthSourceHost
		u.ExternalSubject = "host-subject"
	})
	for _, tc := range []struct {
		user *models.User
		code string
	}{{svc, services.ServiceAccountCode}, {host, services.HostUserCode}} {
		for _, path := range []string{"/api/v1/users/%d/password", "/api/v1/users/%d/password-reset"} {
			w := apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf(path, tc.user.ID), passwordBody(newPassword), f.admin.APIKey)
			assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s %s", tc.user.Email, path)
			assert.Contains(t, w.Body.String(), tc.code)
		}
	}
	assert.Empty(t, f.mailer.GetEmails())

	// SSO-provisioned users may be given a local password (Q1).
	sso := newPasswordUser(t, f.db, "sso@tyk.io", false, func(u *models.User) {
		u.AuthSource = models.AuthSourceSSO
		u.Password = ""
	})
	assert.Equal(t, http.StatusOK, f.setPassword(t, f.admin.APIKey, sso.ID, newPassword).Code)
	code, _ := f.login(t, sso.Email, newPassword)
	assert.Equal(t, http.StatusOK, code)
}

func TestAdminPasswordReset_SendsTheEmailOnly(t *testing.T) {
	f := setupPasswordAPI(t)
	before := f.reload(t, f.member.ID).Password

	w := apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf("/api/v1/users/%d/password-reset", f.member.ID), nil, f.admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	emails := f.mailer.GetEmails()
	require.Len(t, emails, 1)
	assert.Equal(t, f.member.Email, emails[0].To)
	assert.Equal(t, "Password Reset", emails[0].Subject)

	u := f.reload(t, f.member.ID)
	assert.Equal(t, before, u.Password, "the password does not change")
	assert.NotEmpty(t, u.ResetToken)
}

func TestAdminPasswordReset_DisabledUserIsRefused(t *testing.T) {
	f := setupPasswordAPI(t)
	require.NoError(t, models.SetDisabled(f.db, f.member.ID, true))

	w := apitest.PerformAuthRequest(f.router, "POST", fmt.Sprintf("/api/v1/users/%d/password-reset", f.member.ID), nil, f.admin.APIKey)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), services.UserDisabledCode)
	assert.Empty(t, f.mailer.GetEmails())
}

// PATCH /users/{id} dropped a password silently; it now says where to set it.
func TestUpdateUser_PasswordIsRefused(t *testing.T) {
	f := setupPasswordAPI(t)
	before := f.reload(t, f.member.ID).Password
	path := fmt.Sprintf("/api/v1/users/%d", f.member.ID)

	body := map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": map[string]interface{}{
		"name": "Renamed", "password": newPassword,
	}}}
	w := apitest.PerformAuthRequest(f.router, "PATCH", path, body, f.admin.APIKey)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), PasswordNotPatchableCode)
	assert.Contains(t, w.Body.String(), fmt.Sprintf("POST /users/%d/password", f.member.ID))
	u := f.reload(t, f.member.ID)
	assert.Equal(t, before, u.Password)
	assert.Equal(t, f.member.Name, u.Name, "nothing else changes either")

	// No password (or an empty one, which never set anything) is fine.
	for _, attrs := range []map[string]interface{}{{"name": "Renamed"}, {"name": "Renamed again", "password": ""}} {
		body = map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": attrs}}
		w = apitest.PerformAuthRequest(f.router, "PATCH", path, body, f.admin.APIKey)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
}
