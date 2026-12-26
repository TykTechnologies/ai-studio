package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// signInTool signs in the coding tool of client /x/claude-code by the device
// grant.
func (f *deviceFixture) signInTool(t *testing.T) AccessTokenResponse {
	t.Helper()
	code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
	require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
	require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "approve", f.appID))
	status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}})
	require.Equal(t, http.StatusOK, status, body)
	var tok AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &tok))
	return tok
}

func (f *deviceFixture) refreshTool(refreshToken string) (int, OAuthErrorResponse, AccessTokenResponse) {
	status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	var oe OAuthErrorResponse
	var tok AccessTokenResponse
	_ = json.Unmarshal([]byte(body), &oe)
	_ = json.Unmarshal([]byte(body), &tok)
	return status, oe, tok
}

func (f *tokenFixture) refreshRow(t *testing.T, value string) models.RefreshToken {
	t.Helper()
	var rt models.RefreshToken
	require.NoError(t, f.db.Where("token_hash = ?", models.HashOAuthSecret(value)).First(&rt).Error)
	return rt
}

// age moves the family of a refresh token d into the past.
func (f *tokenFixture) age(t *testing.T, refreshToken string, d time.Duration) {
	t.Helper()
	var rows []models.RefreshToken
	require.NoError(t, f.db.Where("family_id = ?", f.refreshRow(t, refreshToken).FamilyID).Find(&rows).Error)
	for _, r := range rows {
		require.NoError(t, f.db.Model(&r).UpdateColumn("created_at", r.CreatedAt.Add(-d)).Error)
	}
}

// jx61: a coding tool's sign-in is renewed until it is
// OAUTH_SIGN_IN_MAX_LIFETIME old, counted from the sign-in and not from the
// last refresh; then the user signs in again. Other clients have no such end.
func TestSignInMaxLifetime(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	trail := &keptAudit{}
	f.api.service.SetAuditService(trail)
	max := config.Get("").OAuthSignInMaxLifetime
	require.Equal(t, 720*time.Hour, max)

	first := f.signInTool(t)
	f.age(t, first.RefreshToken, max-time.Hour)
	status, oe, second := f.refreshTool(first.RefreshToken)
	require.Equal(t, http.StatusOK, status, oe.ErrorDescription)
	assert.WithinDuration(t, time.Now().Add(time.Hour), f.refreshRow(t, second.RefreshToken).ExpiresAt, time.Minute,
		"the new refresh token ends with the sign-in")

	// Of a refresh token whose own expiry is later, as one issued before
	// the limit was lowered.
	f.age(t, second.RefreshToken, 2*time.Hour)
	require.NoError(t, f.db.Model(&models.RefreshToken{}).Where("token_hash = ?", models.HashOAuthSecret(second.RefreshToken)).
		UpdateColumn("expires_at", time.Now().Add(100*time.Hour)).Error)
	status, oe, _ = f.refreshTool(second.RefreshToken)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_grant", oe.Error)
	assert.Contains(t, oe.ErrorDescription, "Sign in again")
	assert.Nil(t, f.refreshRow(t, second.RefreshToken).RevokedAt)
	assert.Empty(t, trail.recs, "the end of a sign-in is no reuse")

	other := f.exchange(t)
	f.age(t, other.RefreshToken, 2*max)
	next := f.refresh(t, other.RefreshToken)
	assert.WithinDuration(t, time.Now().Add(config.Get("").OAuthRefreshTokenTTL), f.refreshRow(t, next.RefreshToken).ExpiresAt, time.Minute)
}

// jx61: a used refresh token or authorization code that comes back is in the
// audit trail, once for the sign-in it revokes and without the credential. A
// token that was only revoked is not a reuse.
func TestTokenReuseIsAudited(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	trail := &keptAudit{}
	f.api.service.SetAuditService(trail)
	only := func(t *testing.T, action string) (*models.AuditRecord, string) {
		t.Helper()
		require.Len(t, trail.recs, 1)
		rec := trail.recs[0]
		trail.recs = nil
		all, err := json.Marshal(rec)
		require.NoError(t, err)
		assert.Equal(t, action, rec.Action)
		assert.Equal(t, f.user.ID, rec.UserID)
		assert.Equal(t, f.user.Email, rec.UserEmail)
		assert.Equal(t, testRemoteAddr, rec.IP)
		assert.Equal(t, "oauth_client", rec.ResourceType)
		return rec, string(all)
	}
	secretFree := func(t *testing.T, rec string, values ...string) {
		t.Helper()
		for _, v := range values {
			assert.NotContains(t, rec, v)
			assert.NotContains(t, rec, models.HashOAuthSecret(v))
		}
	}

	t.Run("a coding tool's refresh token", func(t *testing.T) {
		first := f.signInTool(t)
		status, _, second := f.refreshTool(first.RefreshToken)
		require.Equal(t, http.StatusOK, status)
		assert.Empty(t, trail.recs, "a refresh is no reuse")

		// Claude Code's sessions share the sign-in: it stays (d5wx.450).
		for range 3 {
			status, oe, _ := f.refreshTool(first.RefreshToken)
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, "invalid_grant", oe.Error)
		}
		status, _, third := f.refreshTool(second.RefreshToken)
		assert.Equal(t, http.StatusOK, status)

		details := func(rec *models.AuditRecord) (d map[string]any) {
			require.NoError(t, json.Unmarshal([]byte(rec.Diff), &d))
			assert.Equal(t, models.AgentTypeClaudeCode, d["agent_type"])
			assert.Equal(t, rec.IP, d["address"])
			assert.EqualValues(t, f.user.ID, d["user_id"])
			assert.Equal(t, f.refreshRow(t, first.RefreshToken).FamilyID, d["sign_in"])
			assert.Equal(t, f.refreshRow(t, first.RefreshToken).ClientID, rec.ResourceID)
			assert.Equal(t, "/x/claude-code/oauth/token", rec.URL)
			assert.Equal(t, "/x/:agentType/oauth/token", rec.Route)
			return d
		}
		rec, all := only(t, "OAuth Token Refused")
		assert.Equal(t, "refresh token", details(rec)["reused"])
		assert.Contains(t, rec.Error, "the sign-in stays")
		secretFree(t, all, first.RefreshToken, second.RefreshToken, first.AccessToken, second.AccessToken)

		// The user signs in again soon after.
		again := f.signInTool(t)
		rec, all = only(t, "OAuth Sign-In Revoked")
		assert.NotEmpty(t, details(rec)["refused_at"])
		assert.NotEmpty(t, details(rec)["replacement_until"])
		assert.Equal(t, f.refreshRow(t, again.RefreshToken).FamilyID, details(rec)["new_sign_in"])
		assert.Contains(t, rec.Error, "signed in again")
		secretFree(t, all, first.RefreshToken, third.RefreshToken, again.RefreshToken, third.AccessToken, again.AccessToken)
		status, _, _ = f.refreshTool(third.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status, "the earlier sign-in is over")
		status, _, _ = f.refreshTool(again.RefreshToken)
		assert.Equal(t, http.StatusOK, status)
		assert.Empty(t, trail.recs)
		revoked := f.refreshRow(t, first.RefreshToken)
		by := f.refreshRow(t, again.RefreshToken)

		// Then on the first machine, whose sign-in was revoked.
		status, _, _ = f.refreshTool(again.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		trail.recs = nil
		replacement := f.signInTool(t)
		rec, all = only(t, "OAuth Sign-In Kept")
		assert.Contains(t, rec.Error, "replaces a sign-in")
		var d map[string]any
		require.NoError(t, json.Unmarshal([]byte(rec.Diff), &d))
		assert.Equal(t, by.FamilyID, d["sign_in"])
		assert.Equal(t, revoked.FamilyID, d["replaced_sign_in"])
		assert.Equal(t, f.refreshRow(t, replacement.RefreshToken).FamilyID, d["new_sign_in"])
		assert.NotEmpty(t, d["refused_at"])
		secretFree(t, all, again.RefreshToken, replacement.RefreshToken, again.AccessToken, replacement.AccessToken)

		// One that had run out cannot be replaced, and its record says nothing of it.
		status, _, _ = f.refreshTool(replacement.RefreshToken)
		require.Equal(t, http.StatusOK, status)
		status, _, _ = f.refreshTool(replacement.RefreshToken)
		require.Equal(t, http.StatusBadRequest, status)
		require.NoError(t, f.db.Model(&models.RefreshToken{}).Where("user_id = ?", f.user.ID).Update("expires_at", time.Now().Add(-time.Minute)).Error)
		trail.recs = nil
		f.signInTool(t)
		require.Len(t, trail.recs, 2, "both marked sign-ins")
		for _, rec := range trail.recs {
			assert.Equal(t, "OAuth Sign-In Revoked", rec.Action)
			assert.NotContains(t, rec.Error+string(rec.Diff), "replace")
		}
		trail.recs = nil
	})

	t.Run("an authorization code", func(t *testing.T) {
		code := f.code(t, testPKCEChallenge)
		status, _, body := f.token(f.form(code, testPKCEVerifier), nil)
		require.Equal(t, http.StatusOK, status, body)
		for i := range 2 {
			stop := captureLogs(t)
			status, _, _ = f.token(f.form(code, testPKCEVerifier), nil)
			logs := stop()
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, i > 0, strings.Contains(logs, "revoked before, presented by client"), "attempt %d", i+1)
			secretFree(t, logs, code)
		}
		rec, all := only(t, "OAuth Token Reuse")
		assert.Equal(t, "/oauth/token", rec.URL)
		assert.Equal(t, "/oauth/token", rec.Route)
		assert.Equal(t, f.client.ClientID, rec.ResourceID)
		assert.Contains(t, string(rec.Diff), "authorization code")
		secretFree(t, all, code)
	})

	t.Run("a revoked token", func(t *testing.T) {
		tok := f.signInTool(t)
		trail.recs = nil // what became of the sign-ins above
		_, err := services.NewOAuthTokenService(f.db, 0, 0).RevokeUser(f.user.ID)
		require.NoError(t, err)
		status, _, _ := f.refreshTool(tok.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Empty(t, trail.recs)
	})
}
