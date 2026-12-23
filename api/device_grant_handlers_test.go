package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// withDeviceGrant runs the test with the device grant served (Enterprise),
// or not.
func withDeviceGrant(t *testing.T, on bool) {
	t.Helper()
	prev := deviceGrantAvailable
	deviceGrantAvailable = func() bool { return on }
	t.Cleanup(func() { deviceGrantAvailable = prev })
}

type deviceFixture struct {
	*tokenFixture
	publicID string
}

// newDeviceFixture is the token fixture plus a public client registered for
// the device grant, with the user signed in to Studio.
func newDeviceFixture(t *testing.T) *deviceFixture {
	t.Helper()
	f := newTokenFixture(t)
	// The sign-in clients, which only the Enterprise Edition seeds.
	require.NoError(t, models.EnsureSignInClients(f.db))
	client, _, err := services.NewOAuthClientService(f.db).CreateClientWithAuthMethod("Coding CLI", []string{fixtureRedirect}, &f.user.ID, "mcp",
		"none", []string{services.DeviceCodeGrantType, "refresh_token"})
	require.NoError(t, err)
	user := f.user
	f.auth.SimulateAuthenticatedUser = &user
	return &deviceFixture{tokenFixture: f, publicID: client.ClientID}
}

func (f *deviceFixture) start(t *testing.T, form url.Values) (int, DeviceAuthorizationResponse, OAuthErrorResponse) {
	t.Helper()
	w := performOAuthRequest(f.router, "POST", "/oauth/device_authorization", form.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var ok DeviceAuthorizationResponse
	var oe OAuthErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &ok)
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	if w.Code == http.StatusOK {
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}
	return w.Code, ok, oe
}

func (f *deviceFixture) poll(deviceCode string) (int, OAuthErrorResponse, string) {
	return f.token(url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {deviceCode}, "client_id": {f.publicID}}, nil)
}

func (f *deviceFixture) decide(userCode, decision string, appID uint) int {
	w := performOAuthRequest(f.router, "POST", "/auth/device_decision",
		map[string]any{"user_code": userCode, "decision": decision, "app_id": appID}, nil)
	return w.Code
}

// pollAfterInterval polls once the interval has passed (by moving the last
// poll back), so the answer is not slow_down.
func (f *deviceFixture) pollAfterInterval(t *testing.T, deviceCode string) (int, OAuthErrorResponse, string) {
	t.Helper()
	require.NoError(t, f.db.Model(&models.DeviceAuthorization{}).Where("last_polled_at IS NOT NULL").
		Update("last_polled_at", time.Now().Add(-time.Minute)).Error)
	return f.poll(deviceCode)
}

func TestDeviceGrant_Metadata(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	w := performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var md map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
	// RFC 8414 section 2: issuer and response_types_supported are required;
	// token_endpoint because the server supports more than the implicit grant.
	for _, k := range []string{"issuer", "token_endpoint", "response_types_supported", "device_authorization_endpoint"} {
		assert.NotEmpty(t, md[k], k)
	}
	assert.True(t, strings.HasSuffix(md["device_authorization_endpoint"].(string), "/oauth/device_authorization"))
	assert.Contains(t, md["grant_types_supported"], services.DeviceCodeGrantType)

	withDeviceGrant(t, false)
	w = performOAuthRequest(f.router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	md = nil
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
	assert.NotContains(t, md, "device_authorization_endpoint", "Community Edition: not advertised")
	assert.NotContains(t, md["grant_types_supported"], services.DeviceCodeGrantType)
}

func TestDeviceGrant_CommunityEdition(t *testing.T) {
	withDeviceGrant(t, false)
	f := newDeviceFixture(t)
	code, _, _ := f.start(t, url.Values{"client_id": {f.publicID}})
	assert.Equal(t, http.StatusPaymentRequired, code)
	status, oe, _ := f.poll("whatever")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "unsupported_grant_type", oe.Error)
	assert.Equal(t, http.StatusPaymentRequired, f.decide("BCDF-GHJK", "deny", 0))
}

func TestDeviceGrant_Flow(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)

	t.Run("approve", func(t *testing.T) {
		code, start, _ := f.start(t, url.Values{"client_id": {f.publicID}, "scope": {"mcp"}})
		require.Equal(t, http.StatusOK, code)
		assert.NotEmpty(t, start.DeviceCode)
		assert.Equal(t, 600, start.ExpiresIn)
		assert.Equal(t, 5, start.Interval)
		assert.True(t, strings.HasSuffix(start.VerificationURI, "/oauth/device"), start.VerificationURI)
		assert.Equal(t, start.VerificationURI+"?user_code="+start.UserCode, start.VerificationURIComplete)

		status, oe, _ := f.poll(start.DeviceCode)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "authorization_pending", oe.Error)
		_, oe, _ = f.poll(start.DeviceCode)
		assert.Equal(t, "slow_down", oe.Error, "a poll sooner than the interval")

		w := performOAuthRequest(f.router, "GET", "/auth/device_details?user_code="+url.QueryEscape(start.UserCode), nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var details DeviceDetailsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &details))
		assert.Equal(t, f.publicID, details.ClientID)
		assert.Equal(t, "Coding CLI", details.ClientName)
		assert.Equal(t, "mcp", details.Scope)
		assert.False(t, details.SelfRegistered, "a provisioned client (it has an owner)")
		require.Len(t, details.Apps, 1)
		assert.Equal(t, f.appID, details.Apps[0].ID)

		// zcgh hides an agent's App from a sign-in only: an MCP client's
		// device page still lists it.
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		w = performOAuthRequest(f.router, "GET", "/auth/device_details?user_code="+url.QueryEscape(start.UserCode), nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var agentDetails DeviceDetailsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &agentDetails))
		require.Len(t, agentDetails.Apps, 1, "not a sign-in: the agent's App is listed")
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
			"kind": models.AppKindApp, "agent_status": ""}).Error)

		require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "approve", f.appID))
		assert.Equal(t, http.StatusNotFound, f.decide(start.UserCode, "approve", f.appID), "single use")

		status, _, body := f.pollAfterInterval(t, start.DeviceCode)
		require.Equal(t, http.StatusOK, status, body)
		var tokens AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &tokens))
		assert.True(t, strings.HasPrefix(tokens.AccessToken, services.AccessTokenPrefix))
		assert.NotEmpty(t, tokens.RefreshToken)
		assert.Equal(t, "Bearer", tokens.TokenType)
		var at models.AccessToken
		require.NoError(t, f.db.Where("token = ?", models.HashOAuthSecret(tokens.AccessToken)).Take(&at).Error)
		assert.Equal(t, f.user.ID, at.UserID)
		require.NotNil(t, at.AppID)
		assert.Equal(t, f.appID, *at.AppID)

		status, oe, _ = f.poll(start.DeviceCode)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error, "a device code gives tokens once")
	})

	t.Run("deny", func(t *testing.T) {
		_, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
		require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "deny", 0))
		_, oe, _ := f.poll(start.DeviceCode)
		assert.Equal(t, "access_denied", oe.Error)
	})

	t.Run("expiry", func(t *testing.T) {
		_, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
		require.NoError(t, f.db.Model(&models.DeviceAuthorization{}).Where("status = ?", models.DeviceAuthPending).
			Update("expires_at", time.Now().Add(-time.Second)).Error)
		assert.Equal(t, http.StatusNotFound, f.decide(start.UserCode, "approve", f.appID))
		_, oe, _ := f.poll(start.DeviceCode)
		assert.Equal(t, "expired_token", oe.Error)
	})

	t.Run("an App that is not the user's is refused", func(t *testing.T) {
		_, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
		other := models.User{Email: "other-device@example.com", Name: "Other"}
		require.NoError(t, f.db.Create(&other).Error)
		app, err := services.NewService(f.db).CreateApp("Other App", "", other.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, f.decide(start.UserCode, "approve", app.ID))
		_, oe, _ := f.pollAfterInterval(t, start.DeviceCode)
		assert.Equal(t, "authorization_pending", oe.Error, "still pending")
	})

	t.Run("a user disabled after approving gets no tokens", func(t *testing.T) {
		_, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
		require.Equal(t, http.StatusNoContent, f.decide(start.UserCode, "approve", f.appID))
		require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", true).Error)
		t.Cleanup(func() { f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", false) })
		_, oe, _ := f.poll(start.DeviceCode)
		assert.Equal(t, "invalid_grant", oe.Error)
	})
}

func TestDeviceGrant_ClientChecks(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)

	code, _, oe := f.start(t, url.Values{})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_request", oe.Error, "client_id is required")

	code, _, oe = f.start(t, url.Values{"client_id": {"no-such-client"}})
	assert.Equal(t, http.StatusUnauthorized, code)
	assert.Equal(t, "invalid_client", oe.Error)

	// The fixture's confidential client did not register the device grant.
	code, _, oe = f.start(t, url.Values{"client_id": {f.client.ClientID}, "client_secret": {f.clientSecret}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "unauthorized_client", oe.Error)

	code, _, oe = f.start(t, url.Values{"client_id": {f.publicID}, "scope": {"admin"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_scope", oe.Error)

	// Another client cannot redeem the code.
	_, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
	other, _, err := services.NewOAuthClientService(f.db).CreateClientWithAuthMethod("Other CLI", []string{fixtureRedirect}, &f.user.ID, "mcp",
		"none", []string{services.DeviceCodeGrantType})
	require.NoError(t, err)
	_, oe, _ = f.token(url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}, "client_id": {other.ClientID}}, nil)
	assert.Equal(t, "invalid_grant", oe.Error)
}

func TestDeviceGrant_UserCodeEntryIsRateLimited(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	f.api.authThrottle = newAuthThrottle()
	for i := 0; i < limitDeviceCodeUser.Max; i++ {
		w := performOAuthRequest(f.router, "GET", "/auth/device_details?user_code=BCDF-GHJK", nil, nil)
		require.Equal(t, http.StatusNotFound, w.Code)
	}
	w := performOAuthRequest(f.router, "GET", "/auth/device_details?user_code=BCDF-GHJK", nil, nil)
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "failed entries are limited per user")
}

// znqr.100: the device grant is for clients Studio provisions. Dynamic
// registration does not offer it, and a self-registered client that has it
// anyway (stored before the rule) cannot start a device sign-in.
func TestDeviceGrant_SelfRegisteredClientsRefused(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	register := func(grants ...string) *httptest.ResponseRecorder {
		return performOAuthRequest(f.router, "POST", "/oauth/register_client", map[string]any{
			"client_name": "Claude Code", "redirect_uris": []string{fixtureRedirect},
			"token_endpoint_auth_method": "none", "grant_types": grants,
		}, nil)
	}
	w := register(services.DeviceCodeGrantType, "refresh_token")
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// VS Code asks for every grant type the metadata advertises (znqr.439).
	w = register("authorization_code", "refresh_token", services.DeviceCodeGrantType)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var registered RegisterOAuthClientOutput
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &registered))
	assert.Equal(t, []string{"authorization_code", "refresh_token"}, registered.GrantTypes)
	status, _, refused := f.start(t, url.Values{"client_id": {registered.ClientID}})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "unauthorized_client", refused.Error)

	selfRegistered, _, err := services.NewOAuthClientService(f.db).CreateClientWithAuthMethod("Claude Code", []string{fixtureRedirect}, nil, "mcp",
		"none", []string{services.DeviceCodeGrantType})
	require.NoError(t, err)
	require.True(t, selfRegistered.SelfRegistered)
	code, _, oe := f.start(t, url.Values{"client_id": {selfRegistered.ClientID}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "unauthorized_client", oe.Error)
	var n int64
	require.NoError(t, f.db.Model(&models.DeviceAuthorization{}).Where("client_id = ?", selfRegistered.ClientID).Count(&n).Error)
	assert.Zero(t, n, "no code was issued")
}
