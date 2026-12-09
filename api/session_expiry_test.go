package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// C-M1: a session ends server-side when its cookie does. The expiry is
// stored at sign-in, and a session token past it no longer authenticates,
// however long the browser (or anyone holding a copy) keeps the cookie.
func TestSessionExpiresServerSide(t *testing.T) {
	f := setupPasswordAPI(t)
	before := time.Now()
	code, cookie := f.login(t, f.member.Email, oldPassword)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, cookie)

	u := f.reload(t, f.member.ID)
	require.NotNil(t, u.SessionExpiresAt, "the expiry is stored at sign-in")
	assert.WithinDuration(t, cookie.Expires, *u.SessionExpiresAt, time.Second, "server-side expiry matches the cookie")
	assert.True(t, u.SessionExpiresAt.After(before))
	require.Equal(t, http.StatusOK, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code)

	// Past its expiry, the same cookie is refused and nothing else changes.
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.member.ID).
		Update("session_expires_at", time.Now().Add(-time.Minute)).Error)
	assert.Equal(t, http.StatusUnauthorized, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code)

	// A session from before the expiry was stored (none recorded) is not
	// honored either.
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.member.ID).
		Update("session_expires_at", nil).Error)
	assert.Equal(t, http.StatusUnauthorized, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code)

	// Signing in again starts a new session.
	code, fresh := f.login(t, f.member.Email, oldPassword)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, fresh)
	assert.Equal(t, http.StatusOK, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, fresh).Code)
}

// C-M1: changing the password with an emailed reset token ends the
// sessions the old password opened, as every other password change does.
func TestResetPasswordEndsTheSession(t *testing.T) {
	f := setupPasswordAPI(t)
	code, cookie := f.login(t, f.member.Email, oldPassword)
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, cookie)
	require.Equal(t, http.StatusOK, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code)

	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.member.ID).Updates(map[string]interface{}{
		"reset_token": "emailed-token", "reset_token_expiry": time.Now().Add(time.Hour),
	}).Error)
	body := map[string]interface{}{"data": map[string]interface{}{"type": "reset-password",
		"attributes": map[string]interface{}{"token": "emailed-token", "password": newPassword}}}
	w := apitest.PerformRequest(f.router, "POST", "/auth/reset-password", body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Equal(t, http.StatusUnauthorized, f.withCookie(t, "GET", "/common/me?skip_entitlements=true", nil, cookie).Code,
		"the session from before the reset is gone")
	u := f.reload(t, f.member.ID)
	assert.Empty(t, u.SessionToken)
	assert.Nil(t, u.SessionExpiresAt)
	assert.Empty(t, u.ResetToken, "the reset token is single-use")

	code, _ = f.login(t, f.member.Email, newPassword)
	assert.Equal(t, http.StatusOK, code, "the new password signs in")
}
