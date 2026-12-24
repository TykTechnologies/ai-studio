package api

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/require"
)

// exchange redeems a fresh code and returns the token response.
func (f *tokenFixture) exchange(t *testing.T) AccessTokenResponse {
	t.Helper()
	status, _, body := f.token(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
	require.Equal(t, http.StatusOK, status, body)
	var resp AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	return resp
}

func (f *tokenFixture) refreshForm(refreshToken string) url.Values {
	return url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refreshToken},
		"client_id": {f.client.ClientID}, "client_secret": {f.clientSecret},
	}
}

func (f *tokenFixture) refresh(t *testing.T, refreshToken string) AccessTokenResponse {
	t.Helper()
	status, _, body := f.token(f.refreshForm(refreshToken), nil)
	require.Equal(t, http.StatusOK, status, body)
	var resp AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	return resp
}

// accessTokenValid reports whether the gateway would find token.
func (f *tokenFixture) accessTokenValid(token string) bool {
	_, err := services.NewAccessTokenService(f.db).GetValidAccessTokenByToken(token)
	return err == nil
}

// The token endpoint issues a short-lived token of its own and a refresh
// token, never the App's key.
func TestHandleOAuthToken_IssuesTokensNotAppSecret(t *testing.T) {
	f := newTokenFixture(t)
	var cred models.Credential
	require.NoError(t, f.db.Joins("JOIN apps ON apps.credential_id = credentials.id").Where("apps.id = ?", f.appID).First(&cred).Error)

	w := performOAuthRequest(f.router, "POST", "/oauth/token", f.form(f.code(t, testPKCEChallenge), testPKCEVerifier).Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var resp AccessTokenResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.True(t, strings.HasPrefix(resp.AccessToken, services.AccessTokenPrefix), resp.AccessToken)
	require.True(t, strings.HasPrefix(resp.RefreshToken, services.RefreshTokenPrefix), resp.RefreshToken)
	require.Equal(t, "Bearer", resp.TokenType)
	require.Equal(t, int(config.Get("").OAuthAccessTokenTTL.Seconds()), resp.ExpiresIn)
	require.Positive(t, resp.ExpiresIn)
	require.Equal(t, "mcp", resp.Scope)
	require.NotContains(t, w.Body.String(), cred.Secret, "the App secret must never be returned")
	require.True(t, f.accessTokenValid(resp.AccessToken))

	var at models.AccessToken
	require.NoError(t, f.db.Where("token = ?", models.HashOAuthSecret(resp.AccessToken)).First(&at).Error)
	require.NotNil(t, at.AppID)
	require.Equal(t, f.appID, *at.AppID)
	require.Equal(t, f.user.ID, at.UserID)
}

// The refresh_token grant rotates: each refresh token is good once, and a
// second use revokes every token of the family.
func TestHandleOAuthToken_RefreshRotatesAndReuseRevokesFamily(t *testing.T) {
	f := newTokenFixture(t)
	first := f.exchange(t)

	second := f.refresh(t, first.RefreshToken)
	require.NotEqual(t, first.AccessToken, second.AccessToken)
	require.NotEqual(t, first.RefreshToken, second.RefreshToken)
	require.True(t, strings.HasPrefix(second.AccessToken, services.AccessTokenPrefix))
	require.True(t, f.accessTokenValid(first.AccessToken), "rotation leaves the earlier access token to expire")
	require.True(t, f.accessTokenValid(second.AccessToken))

	// The first refresh token again: reuse.
	status, oe, body := f.token(f.refreshForm(first.RefreshToken), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error)

	require.False(t, f.accessTokenValid(first.AccessToken), "reuse revokes the family's access tokens")
	require.False(t, f.accessTokenValid(second.AccessToken), "reuse revokes the family's newest access token too")
	status, oe, body = f.token(f.refreshForm(second.RefreshToken), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error, "the family's newest refresh token is revoked")

	// Another family is untouched.
	other := f.exchange(t)
	require.True(t, f.accessTokenValid(other.AccessToken))
	f.refresh(t, other.RefreshToken)
}

// A code presented again after it was redeemed revokes the tokens the
// first redemption issued.
func TestHandleOAuthToken_ReusedCodeRevokesItsTokens(t *testing.T) {
	f := newTokenFixture(t)
	code := f.code(t, testPKCEChallenge)

	status, _, body := f.token(f.form(code, testPKCEVerifier), nil)
	require.Equal(t, http.StatusOK, status, body)
	var issued AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &issued))
	refreshed := f.refresh(t, issued.RefreshToken)
	require.True(t, f.accessTokenValid(refreshed.AccessToken))

	status, oe, body := f.token(f.form(code, testPKCEVerifier), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error)

	require.False(t, f.accessTokenValid(issued.AccessToken))
	require.False(t, f.accessTokenValid(refreshed.AccessToken), "tokens refreshed from the code's family are revoked too")
	status, oe, _ = f.token(f.refreshForm(refreshed.RefreshToken), nil)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "invalid_grant", oe.Error)
}

// A refresh is refused, without consuming the token, when another client
// presents it; and refused when the user or App is no longer allowed.
func TestHandleOAuthToken_RefreshChecks(t *testing.T) {
	f := newTokenFixture(t)

	t.Run("missing parameters", func(t *testing.T) {
		status, oe, body := f.token(url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client.ClientID}}, nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_request", oe.Error)
	})

	t.Run("unknown refresh token", func(t *testing.T) {
		status, oe, body := f.token(f.refreshForm(services.RefreshTokenPrefix+"unknown"), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
	})

	t.Run("client authentication is required", func(t *testing.T) {
		issued := f.exchange(t)
		form := f.refreshForm(issued.RefreshToken)
		form.Set("client_secret", "wrong")
		status, oe, body := f.token(form, nil)
		require.Equal(t, http.StatusUnauthorized, status, body)
		require.Equal(t, "invalid_client", oe.Error)
		f.refresh(t, issued.RefreshToken) // not consumed
	})

	t.Run("another client's refresh token", func(t *testing.T) {
		issued := f.exchange(t)
		other, otherSecret, err := services.NewOAuthClientService(f.db).CreateClient("Other", []string{fixtureRedirect}, &f.user.ID, "mcp")
		require.NoError(t, err)
		status, oe, body := f.token(url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {issued.RefreshToken},
			"client_id": {other.ClientID}, "client_secret": {otherSecret},
		}, nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
		require.True(t, f.accessTokenValid(issued.AccessToken), "nothing is revoked")
		f.refresh(t, issued.RefreshToken) // not consumed
	})

	t.Run("inactive app", func(t *testing.T) {
		issued := f.exchange(t)
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("is_active", false).Error)
		defer func() {
			require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("is_active", true).Error)
		}()
		status, oe, body := f.token(f.refreshForm(issued.RefreshToken), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
	})

	t.Run("inactive app credential", func(t *testing.T) {
		issued := f.exchange(t)
		credentials := f.db.Model(&models.Credential{}).Where("id = (SELECT credential_id FROM apps WHERE id = ?)", f.appID)
		require.NoError(t, credentials.Update("active", false).Error)
		defer func() {
			require.NoError(t, f.db.Model(&models.Credential{}).Where("id = (SELECT credential_id FROM apps WHERE id = ?)", f.appID).Update("active", true).Error)
		}()
		status, oe, body := f.token(f.refreshForm(issued.RefreshToken), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
		require.Equal(t, "App credentials are inactive.", oe.ErrorDescription)

		status, oe, body = f.token(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error, "a code is refused too")
		require.Equal(t, "App credentials are inactive.", oe.ErrorDescription)
	})

	t.Run("disabled user", func(t *testing.T) {
		issued := f.exchange(t)
		require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", true).Error)
		defer func() {
			require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", false).Error)
		}()
		status, oe, body := f.token(f.refreshForm(issued.RefreshToken), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
	})

	t.Run("app no longer owned by the user", func(t *testing.T) {
		issued := f.exchange(t)
		other := models.User{Email: "c3-other@example.com", Name: "Other", EmailVerified: true}
		require.NoError(t, other.SetPassword("password123"))
		require.NoError(t, f.db.Create(&other).Error)
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("user_id", other.ID).Error)
		defer func() {
			require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("user_id", f.user.ID).Error)
		}()
		status, oe, body := f.token(f.refreshForm(issued.RefreshToken), nil)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, "invalid_grant", oe.Error)
	})
}

// The metadata advertises the refresh_token grant.
func TestOAuthMetadataAdvertisesRefreshGrant(t *testing.T) {
	withDeviceGrant(t, false) // the device grant has its own test
	_, router, _, _, _, _, _ := setupTestAPIWithMocks(t)
	w := performOAuthRequest(router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var metadata OAuthServerMetadata
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	require.ElementsMatch(t, []string{"authorization_code", "refresh_token"}, metadata.GrantTypesSupported)
}

// The refresh grant's logs carry no token, whatever path a request takes.
func TestHandleOAuthToken_RefreshLogsNoSecrets(t *testing.T) {
	f := newTokenFixture(t)
	first := f.exchange(t)

	var buf bytes.Buffer
	savedOut, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(savedOut); log.SetFlags(savedFlags) }()

	second := f.refresh(t, first.RefreshToken)                   // success
	f.token(f.refreshForm(first.RefreshToken), nil)              // reuse
	f.token(f.refreshForm(services.RefreshTokenPrefix+"x"), nil) // unknown

	logs := buf.String()
	require.NotEmpty(t, logs)
	for _, secret := range []string{first.RefreshToken, first.AccessToken, second.RefreshToken, second.AccessToken, services.RefreshTokenPrefix + "x"} {
		require.NotContains(t, logs, secret)
	}
}
