package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// accessTokenCount counts the access tokens stored, so a refusal can show
// it minted none.
func accessTokenCount(t *testing.T, f *tokenFixture) int64 {
	t.Helper()
	var n int64
	require.NoError(t, f.db.Unscoped().Model(&models.AccessToken{}).Count(&n).Error)
	return n
}

// assertLLMRefused: the answer is invalid_scope and no access token was
// stored.
func assertLLMRefused(t *testing.T, f *tokenFixture, before int64, status int, oe OAuthErrorResponse, body string) {
	t.Helper()
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Equal(t, "invalid_scope", oe.Error, body)
	assert.Equal(t, before, accessTokenCount(t, f), "no token minted")
}

// Only a sign-in client's token may hold the llm scope (znqr.32,
// services.CheckLLMScope), whatever the grant: a client that is not a
// sign-in client is refused it with invalid_scope, and nothing is minted.
// The stored scopes below are forced to llm, as no earlier step issues it
// to such a client: the check at minting is what holds.
func TestLLMScopeOnlyForSignInClients(t *testing.T) {
	t.Run("authorization_code", func(t *testing.T) {
		f := newTokenFixture(t)
		code := f.code(t, testPKCEChallenge)
		require.NoError(t, f.db.Model(&models.AuthCode{}).Where("client_id = ?", f.client.ClientID).Update("scope", "llm").Error)
		before := accessTokenCount(t, f)
		status, oe, body := f.token(f.form(code, testPKCEVerifier), nil)
		assertLLMRefused(t, f, before, status, oe, body)
	})
	t.Run("refresh_token", func(t *testing.T) {
		f := newTokenFixture(t)
		issued := f.exchange(t)
		require.NoError(t, f.db.Model(&models.RefreshToken{}).Where("client_id = ?", f.client.ClientID).Update("scope", "llm").Error)
		before := accessTokenCount(t, f)
		status, oe, body := f.token(f.refreshForm(issued.RefreshToken), nil)
		assertLLMRefused(t, f, before, status, oe, body)
	})
	t.Run("device_code", func(t *testing.T) {
		withDeviceGrant(t, true)
		f := newDeviceFixture(t)
		code, start, _ := f.start(t, url.Values{"client_id": {f.publicID}, "scope": {"mcp"}})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "approve", f.appID))
		require.NoError(t, f.db.Model(&models.DeviceAuthorization{}).Where("client_id = ?", f.publicID).Update("scope", "llm").Error)
		before := accessTokenCount(t, f.tokenFixture)
		status, oe, body := f.pollAfterInterval(t, start.DeviceCode)
		assertLLMRefused(t, f.tokenFixture, before, status, oe, body)
	})
	t.Run("jwt-bearer: an ID-JAG naming llm", func(t *testing.T) {
		// idjagScope("llm", "") used to return llm.
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		result := f.validator.result
		f.validator.result = func() *ta.IDJAGResult { r := result(); r.Scope = "llm"; return r }
		before := accessTokenCount(t, f.tokenFixture)
		status, oe, body := f.token(f.grant(), nil)
		assertLLMRefused(t, f.tokenFixture, before, status, oe, body)
	})
	t.Run("jwt-bearer: a request for llm", func(t *testing.T) {
		f := newIDJAGAPIFixture(t)
		f.bind(t)
		result := f.validator.result
		f.validator.result = func() *ta.IDJAGResult { r := result(); r.Scope = "mcp llm"; return r }
		before := accessTokenCount(t, f.tokenFixture)
		form := f.grant()
		form.Set("scope", "llm")
		status, oe, body := f.token(form, nil)
		assertLLMRefused(t, f.tokenFixture, before, status, oe, body)

		// Narrowed to mcp, the same ID-JAG is redeemed.
		form.Set("scope", "mcp")
		status, _, body = f.token(form, nil)
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, before+1, accessTokenCount(t, f.tokenFixture))
	})
	t.Run("a sign-in client is issued llm", func(t *testing.T) {
		withDeviceGrant(t, true)
		f := newDeviceFixture(t)
		code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
		require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
		require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "approve", f.appID))
		status, _, body := f.token(url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode},
			"client_id": {models.SignInClientID(models.AgentTypeClaudeCode)}}, nil)
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"scope":"llm"`)
	})
}
