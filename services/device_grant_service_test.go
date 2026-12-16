package services_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitesting "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func TestDeviceGrantService(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	tokens := services.NewOAuthTokenService(db, time.Hour, 48*time.Hour)
	grants := services.NewDeviceGrantService(db, tokens)
	user := models.User{Email: "device@example.com", Name: "Device"}
	require.NoError(t, db.Create(&user).Error)

	start := func(t *testing.T) *services.DeviceAuthorizationStart {
		t.Helper()
		s, err := grants.Start("cli-client", "mcp")
		require.NoError(t, err)
		return s
	}
	row := func(t *testing.T, s *services.DeviceAuthorizationStart) models.DeviceAuthorization {
		t.Helper()
		var r models.DeviceAuthorization
		require.NoError(t, db.Where("device_code_hash = ?", secrets.LookupHash(s.DeviceCode)).Take(&r).Error)
		return r
	}

	t.Run("codes are stored only as keyed hashes", func(t *testing.T) {
		s := start(t)
		assert.Regexp(t, regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`), s.UserCode)
		assert.Equal(t, services.DeviceCodeTTL, s.ExpiresIn)
		assert.Equal(t, services.DeviceCodeInterval, s.Interval)
		r := row(t, s)
		assert.True(t, strings.HasPrefix(r.DeviceCodeHash, secrets.LookupHashKeyedPrefix))
		assert.Equal(t, secrets.LookupHash(services.NormalizeUserCode(s.UserCode)), r.UserCodeHash)
		var raw int64
		require.NoError(t, db.Model(&models.DeviceAuthorization{}).
			Where("device_code_hash = ? OR user_code_hash = ? OR user_code_hash = ?", s.DeviceCode, s.UserCode, services.NormalizeUserCode(s.UserCode)).
			Count(&raw).Error)
		assert.Zero(t, raw, "no raw code is stored")
	})

	t.Run("no key: no codes", func(t *testing.T) {
		secrets.SetEncryptionKey("")
		t.Cleanup(func() { secrets.SetEncryptionKey("test-binary-secret-key-not-for-production") })
		_, err := grants.Start("cli-client", "")
		assert.ErrorIs(t, err, services.ErrDeviceGrantNoKey)
	})

	t.Run("pending, slow_down, approve, redeem once", func(t *testing.T) {
		s := start(t)
		_, err := grants.Poll(s.DeviceCode, "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceAuthPending)
		_, err = grants.Poll(s.DeviceCode, "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceSlowDown, "a poll sooner than the interval")
		assert.Equal(t, 10, row(t, s).IntervalSeconds, "slow_down raises the interval by 5 s")

		_, err = grants.Poll(s.DeviceCode, "other-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceCodeInvalid, "another client's code")

		// The user types the code in lower case and without the dash.
		pending, err := grants.PendingByUserCode(strings.ToLower(strings.ReplaceAll(s.UserCode, "-", "")))
		require.NoError(t, err)
		assert.Equal(t, "cli-client", pending.ClientID)
		appID := uint(7)
		require.NoError(t, grants.Approve(s.UserCode, user.ID, appID))
		assert.ErrorIs(t, grants.Approve(s.UserCode, user.ID, appID), services.ErrUserCodeInvalid, "a user code is approved once")
		assert.ErrorIs(t, grants.Deny(s.UserCode, user.ID), services.ErrUserCodeInvalid)

		issued, err := grants.Poll(s.DeviceCode, "cli-client", nil)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(issued.AccessToken, services.AccessTokenPrefix))
		assert.NotEmpty(t, issued.RefreshToken)
		var at models.AccessToken
		require.NoError(t, db.Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).Take(&at).Error)
		assert.Equal(t, user.ID, at.UserID)
		assert.Equal(t, &appID, at.AppID)
		assert.Equal(t, "cli-client", at.ClientID)

		_, err = grants.Poll(s.DeviceCode, "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceCodeInvalid, "a device code is redeemed once")
	})

	t.Run("check refuses an approved code without redeeming it", func(t *testing.T) {
		s := start(t)
		require.NoError(t, grants.Approve(s.UserCode, user.ID, 7))
		refused := assert.AnError
		_, err := grants.Poll(s.DeviceCode, "cli-client", func(*models.DeviceAuthorization) error { return refused })
		assert.ErrorIs(t, err, refused)
		assert.Equal(t, models.DeviceAuthApproved, row(t, s).Status)
	})

	t.Run("deny", func(t *testing.T) {
		s := start(t)
		require.NoError(t, grants.Deny(s.UserCode, user.ID))
		_, err := grants.Poll(s.DeviceCode, "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceAccessDenied)
	})

	t.Run("expiry", func(t *testing.T) {
		s := start(t)
		require.NoError(t, db.Model(&models.DeviceAuthorization{}).Where("id = ?", row(t, s).ID).
			Update("expires_at", time.Now().Add(-time.Second)).Error)
		_, err := grants.PendingByUserCode(s.UserCode)
		assert.ErrorIs(t, err, services.ErrUserCodeInvalid)
		assert.ErrorIs(t, grants.Approve(s.UserCode, user.ID, 7), services.ErrUserCodeInvalid, "an expired code cannot be approved")
		_, err = grants.Poll(s.DeviceCode, "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceCodeExpired)

		start(t) // the next request removes expired rows
		var left int64
		require.NoError(t, db.Model(&models.DeviceAuthorization{}).Where("expires_at < ?", time.Now()).Count(&left).Error)
		assert.Zero(t, left)
	})

	t.Run("unknown codes", func(t *testing.T) {
		_, err := grants.PendingByUserCode("BCDF-GHJK")
		assert.ErrorIs(t, err, services.ErrUserCodeInvalid)
		_, err = grants.Poll("not-a-device-code", "cli-client", nil)
		assert.ErrorIs(t, err, services.ErrDeviceCodeInvalid)
	})
}
