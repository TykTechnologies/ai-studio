package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func (f *deviceFixture) startAt(t *testing.T, path string, form url.Values) (int, DeviceAuthorizationResponse, OAuthErrorResponse) {
	t.Helper()
	w := performOAuthRequest(f.router, "POST", path, form.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var ok DeviceAuthorizationResponse
	var oe OAuthErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &ok)
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	return w.Code, ok, oe
}

func TestSignInClients_Seeded(t *testing.T) {
	f := newDeviceFixture(t)
	for _, agentType := range models.SignInAgentTypes {
		var c models.OAuthClient
		require.NoError(t, f.db.Where("agent_type = ?", agentType).First(&c).Error, agentType)
		assert.Equal(t, models.SignInClientID(agentType), c.ClientID)
		assert.Equal(t, "none", c.TokenEndpointAuthMethod)
		assert.Empty(t, c.ClientSecret)
		assert.Equal(t, "llm", c.Scope)
		assert.False(t, c.SelfRegistered, "provisioned by Studio")
		assert.Nil(t, c.UserID)
		assert.True(t, c.AllowsGrantType(services.DeviceCodeGrantType))
	}
	// Seeding again changes nothing.
	require.NoError(t, models.EnsureSignInClients(f.db))
	var n int64
	require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("agent_type <> ''").Count(&n).Error)
	assert.EqualValues(t, len(models.SignInAgentTypes), n)
}

func TestSignInClients_Metadata(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	w := performOAuthRequest(f.router, "GET", "/x/claude-code/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var md OAuthServerMetadata
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
	for name, got := range map[string]string{
		"issuer": md.Issuer, "device": md.DeviceAuthorizationEndpoint, "token": md.TokenEndpoint,
		"revoke": md.RevocationEndpoint, "authorize": md.AuthorizationEndpoint,
	} {
		u, err := url.Parse(got)
		require.NoError(t, err, name)
		assert.True(t, strings.HasPrefix(u.Path, "/x/claude-code"), "%s: %s", name, got)
	}
	assert.True(t, strings.HasSuffix(md.DeviceAuthorizationEndpoint, "/x/claude-code/oauth/device_authorization"))
	assert.True(t, strings.HasSuffix(md.RevocationEndpoint, "/x/claude-code/oauth/revoke"))
	assert.Equal(t, []string{"llm"}, md.ScopesSupported)
	assert.Contains(t, md.GrantTypesSupported, services.DeviceCodeGrantType)
	assert.Empty(t, md.RegistrationEndpoint)

	for _, path := range []string{"/x/claude_code/.well-known/oauth-authorization-server", "/x/nope/.well-known/oauth-authorization-server"} {
		w = performOAuthRequest(f.router, "GET", path, nil, nil)
		assert.Equal(t, http.StatusNotFound, w.Code, path)
	}

	withDeviceGrant(t, false)
	w = performOAuthRequest(f.router, "GET", "/x/claude-code/.well-known/oauth-authorization-server", nil, nil)
	assert.Equal(t, http.StatusPaymentRequired, w.Code, "Community Edition")
}

// A path under /x/ that nothing serves is a JSON 404, never the SPA: a coding
// agent that asks for one cannot read a page.
func TestSignInClients_UnknownPathIsNotTheSPA(t *testing.T) {
	withDeviceGrant(t, true)
	db := apitest.SetupTestDB(t)
	require.NoError(t, models.EnsureSignInClients(db))
	service := apitest.SetupTestService(db)
	authConfig := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	frontend := fstest.MapFS{
		"index.html":     {Data: []byte("<html><head></head><body>SPA</body></html>")},
		"static/x.js":    {Data: []byte("")},
		"logos/logo.png": {Data: []byte("")},
	}
	r := NewAPI(service, true, authService, authConfig, nil, frontend, nil).router

	for _, path := range []string{"/x/claude-code/managed", "/x/claude-code/v1/models", "/x/claude-code", "/x/nope/anything", "/x"} {
		w := apitest.PerformRequest(r, "GET", path, nil)
		assert.Equal(t, http.StatusNotFound, w.Code, path)
		assert.JSONEq(t, `{"error":"not_found"}`, w.Body.String(), path)
	}
	// The routes that exist are served, and other pages stay the SPA's.
	w := apitest.PerformRequest(r, "GET", "/x/claude-code/.well-known/oauth-authorization-server", nil)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = apitest.PerformRequest(r, "GET", "/xyz", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "SPA")
}

// A failure is never a 404 under /x/: Claude Code would drop the policy it
// has and run without one.
func TestSignInClients_FailureIsNotNotFound(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	const path = "/x/claude-code/.well-known/oauth-authorization-server"
	require.NoError(t, f.db.Where("agent_type = ?", models.AgentTypeClaudeCode).Delete(&models.OAuthClient{}).Error)
	w := performOAuthRequest(f.router, "GET", path, nil, nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "a removed client: %s", w.Body.String())

	require.NoError(t, f.db.Migrator().DropTable(&models.OAuthClient{}))
	w = performOAuthRequest(f.router, "GET", path, nil, nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code, "the client cannot be read: %s", w.Body.String())
}

// Claude Code sends no client_id and no scope: the path names the client,
// and the scope is the client's (llm).
func TestSignInClients_DeviceAuthorizationByPath(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)

	code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{"surface": {"claude_code"}})
	require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
	var row models.DeviceAuthorization
	require.NoError(t, f.db.Order("id DESC").First(&row).Error)
	assert.Equal(t, "claude-code", row.ClientID)
	assert.Equal(t, "llm", row.Scope)
	assert.NotEmpty(t, start.UserCode)

	// The same client_id is accepted; another client's is refused.
	code, _, _ = f.startAt(t, "/x/codex/oauth/device_authorization", url.Values{"client_id": {"codex"}})
	assert.Equal(t, http.StatusOK, code)
	code, _, oe = f.startAt(t, "/x/codex/oauth/device_authorization", url.Values{"client_id": {"claude-code"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_client", oe.Error)
	code, _, oe = f.startAt(t, "/x/codex/oauth/device_authorization", url.Values{"client_id": {f.publicID}})
	assert.Equal(t, http.StatusBadRequest, code, "a provisioned client is not reachable under another client's path")
	assert.Equal(t, "invalid_client", oe.Error)

	// A sign-in client is issued llm only.
	code, _, oe = f.startAt(t, "/x/codex/oauth/device_authorization", url.Values{"scope": {"mcp"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_scope", oe.Error)

	// At the root, client_id is still required.
	code, _, oe = f.start(t, url.Values{"surface": {"claude_code"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_request", oe.Error)
	code, _, _ = f.start(t, url.Values{"client_id": {"claude-code"}})
	assert.Equal(t, http.StatusOK, code, "with its client_id, a sign-in client may use the root endpoints")

	// No other client is issued llm.
	code, _, oe = f.start(t, url.Values{"client_id": {f.publicID}, "scope": {"llm"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_scope", oe.Error)
}

// The explicit self_registered flag replaces "no owner", and a client
// dynamic registration creates (no owner) still gets no device sign-in, even
// under a sign-in path.
func TestSignInClients_OwnerlessDCRClientStillRefused(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	w := performOAuthRequest(f.router, "POST", "/oauth/register_client", map[string]any{
		"client_name": "Claude Code", "redirect_uris": []string{fixtureRedirect}, "token_endpoint_auth_method": "none",
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var out RegisterOAuthClientOutput
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	var stored models.OAuthClient
	require.NoError(t, f.db.Where("client_id = ?", out.ClientID).First(&stored).Error)
	assert.True(t, stored.SelfRegistered)
	assert.Nil(t, stored.UserID)

	// Even with the device grant added behind registration's back.
	require.NoError(t, f.db.Model(&stored).Update("grant_types", services.DeviceCodeGrantType).Error)
	code, _, oe := f.start(t, url.Values{"client_id": {out.ClientID}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "unauthorized_client", oe.Error)

	// A sign-in client has no owner either, and is served.
	code, _, _ = f.start(t, url.Values{"client_id": {"generic"}})
	assert.Equal(t, http.StatusOK, code)
}

func TestSignInClients_AuthorizeScope(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	challenge := strings.Repeat("a", 43)
	authorize := func(path string, q url.Values) (int, string) {
		q.Set("response_type", "code")
		q.Set("redirect_uri", "http://127.0.0.1:43127/callback")
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
		q.Set("state", "s")
		w := performOAuthRequest(f.router, "GET", path+"?"+q.Encode(), nil, nil)
		return w.Code, w.Body.String()
	}
	// Under the path, with no client_id: issued llm, sent to consent.
	code, body := authorize("/x/claude-code/oauth/authorize", url.Values{})
	require.Equal(t, http.StatusFound, code, body)
	var pending models.PendingOAuthRequest
	require.NoError(t, f.db.Order("id DESC").First(&pending).Error)
	assert.Equal(t, "claude-code", pending.ClientID)
	assert.Equal(t, "llm", pending.Scope)

	code, body = authorize("/x/claude-code/oauth/authorize", url.Values{"scope": {"mcp"}})
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body, "invalid_scope")

	// Community Edition: not at the root either.
	withDeviceGrant(t, false)
	code, body = authorize("/oauth/authorize", url.Values{"client_id": {"claude-code"}})
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body, "unauthorized_client")
	withDeviceGrant(t, true)

	// Another client asking for llm is refused.
	other, _, err := services.NewOAuthClientService(f.db).CreateClient("Other", []string{"http://127.0.0.1/callback"}, &f.user.ID, "mcp")
	require.NoError(t, err)
	code, body = authorize("/oauth/authorize", url.Values{"client_id": {other.ClientID}, "scope": {"llm"}})
	assert.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body, "invalid_scope")
}

func TestSignInClients_ApprovalBindsProject(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)

	newProject := func(name string, member bool) uint {
		if member {
			id, _ := f.joinProject(t, name)
			return id
		}
		p := models.Project{Name: name, BudgetCode: strings.ToUpper(name), Status: models.ProjectStatusActive}
		require.NoError(t, f.db.Create(&p).Error)
		return p.ID
	}
	details := func(userCode string) DeviceDetailsResponse {
		w := performOAuthRequest(f.router, "GET", "/auth/device_details?user_code="+url.QueryEscape(userCode), nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d DeviceDetailsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		return d
	}
	// A user with projects chooses no App: the project's gives it.
	approve := func(userCode string, projectID *uint) (int, string) {
		in := map[string]any{"user_code": userCode, "decision": "approve"}
		var n int64
		require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("user_id = ?", f.user.ID).Count(&n).Error)
		if n == 0 {
			in["app_id"] = f.appID
		}
		if projectID != nil {
			in["project_id"] = *projectID
		}
		w := performOAuthRequest(f.router, "POST", "/auth/device_decision", in, nil)
		return w.Code, w.Body.String()
	}
	startSignIn := func() string {
		code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
		require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
		return start.UserCode
	}
	bound := func() models.DeviceAuthorization {
		var row models.DeviceAuthorization
		require.NoError(t, f.db.Order("id DESC").First(&row).Error)
		return row
	}

	t.Run("no project", func(t *testing.T) {
		uc := startSignIn()
		d := details(uc)
		assert.Equal(t, models.AgentTypeClaudeCode, d.AgentType)
		assert.Empty(t, d.Projects)
		assert.False(t, d.ProjectRequired)
		listed := func(d DeviceDetailsResponse) []uint {
			var ids []uint
			for _, a := range d.Apps {
				ids = append(ids, a.ID)
			}
			return ids
		}
		require.Contains(t, listed(d), f.appID)
		// zcgh: a sign-in's device page offers no agent's App.
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		assert.NotContains(t, listed(details(uc)), f.appID)
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
			"kind": models.AppKindApp, "agent_status": ""}).Error)
		code, body := approve(uc, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Nil(t, bound().ProjectID)
	})

	alpha := newProject("alpha", true)
	t.Run("the only project", func(t *testing.T) {
		uc := startSignIn()
		d := details(uc)
		require.NotNil(t, d.DefaultProjectID)
		assert.Equal(t, alpha, *d.DefaultProjectID)
		code, body := approve(uc, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		require.NotNil(t, bound().ProjectID)
		assert.Equal(t, alpha, *bound().ProjectID)
	})

	beta := newProject("beta", true)
	outside := newProject("gamma", false)
	t.Run("several projects: choose", func(t *testing.T) {
		uc := startSignIn()
		d := details(uc)
		assert.True(t, d.ProjectRequired)
		assert.Len(t, d.Projects, 2)
		code, body := approve(uc, nil)
		assert.Equal(t, http.StatusBadRequest, code, body)
		code, body = approve(uc, &outside)
		assert.Equal(t, http.StatusBadRequest, code, "not a member: %s", body)
		code, body = approve(uc, &beta)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Equal(t, beta, *bound().ProjectID)
	})

	t.Run("the agent type's default project", func(t *testing.T) {
		require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("agent_type = ?", models.AgentTypeClaudeCode).
			Update("default_project_id", beta).Error)
		uc := startSignIn()
		d := details(uc)
		assert.False(t, d.ProjectRequired)
		assert.Equal(t, beta, *d.DefaultProjectID)
		code, body := approve(uc, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Equal(t, beta, *bound().ProjectID)
	})

	t.Run("project_id for another client", func(t *testing.T) {
		code, start, _ := f.start(t, url.Values{"client_id": {f.publicID}})
		require.Equal(t, http.StatusOK, code)
		code, body := approve(start.UserCode, &alpha)
		assert.Equal(t, http.StatusBadRequest, code, body)
	})
}

// joinProject makes the fixture's user an active member of a new active
// project, with the member App a project gives its member (znqr.171): a
// sign-in bound to the project uses it. It returns the project and the App.
func (f *deviceFixture) joinProject(t *testing.T, name string) (uint, uint) {
	t.Helper()
	p := models.Project{Name: name, BudgetCode: strings.ToUpper(name), Status: models.ProjectStatusActive}
	require.NoError(t, f.db.Create(&p).Error)
	app := f.memberApp(t, name+" member app", p.ID)
	require.NoError(t, f.db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: f.user.ID, Status: models.ProjectMemberActive, AppID: &app}).Error)
	return p.ID, app
}

// memberApp is an active member App of projectID owned by the fixture's
// user, with an active key.
func (f *deviceFixture) memberApp(t *testing.T, name string, projectID uint) uint {
	t.Helper()
	app, err := services.NewService(f.db).CreateApp(name, "", f.user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).Update("active", true).Error)
	require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumns(map[string]any{
		"managed_by_project": true, "project_id": projectID, "kind": models.AppKindProjectMember}).Error)
	return app.ID
}

func (f *deviceFixture) postForm(path string, form url.Values) (int, string) {
	w := performOAuthRequest(f.router, "POST", path, form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	return w.Code, w.Body.String()
}

func (f *deviceFixture) accessRow(t *testing.T, value string) models.AccessToken {
	t.Helper()
	var at models.AccessToken
	require.NoError(t, f.db.Where("token = ?", models.HashOAuthSecret(value)).First(&at).Error)
	return at
}

// An assignment that names no published pack does not stop sign-in: tokens
// are issued and refreshed without a policy. Any other failure to read the
// policy fails the request.
func TestSignInClients_UnpublishedPolicy(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	f.joinProject(t, "alpha")
	require.NoError(t, f.db.Create(&models.AgentPolicyAssignment{AgentType: models.AgentTypeClaudeCode, PackID: "nowhere", PackVersion: "7"}).Error)

	code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{"surface": {"claude_code"}})
	require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
	w := performOAuthRequest(f.router, "POST", "/auth/device_decision", map[string]any{"user_code": start.UserCode, "decision": "approve"}, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	grant := url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}}
	for _, step := range []string{"issue", "refresh"} {
		status, body := f.postForm("/x/claude-code/oauth/token", grant)
		require.Equal(t, http.StatusOK, status, "%s: %s", step, body)
		var tok AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &tok))
		at := f.accessRow(t, tok.AccessToken)
		assert.Equal(t, models.AgentTypeClaudeCode, at.AgentType, step)
		assert.Empty(t, at.PolicyID, step)
		assert.Empty(t, at.PolicyVersion, step)
		var rt models.RefreshToken
		require.NoError(t, f.db.Where("token_hash = ?", models.HashOAuthSecret(tok.RefreshToken)).First(&rt).Error)
		assert.Empty(t, rt.PolicyID, step)
		assert.Empty(t, rt.PolicyVersion, step)
		grant = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}}
	}

	require.NoError(t, f.db.Migrator().DropTable(&models.PolicyPackVersion{}))
	status, body := f.postForm("/x/claude-code/oauth/token", grant)
	assert.Equal(t, http.StatusInternalServerError, status, body)
}

// Claude Code's gateway login, as the spike captured it: every request under
// /x/claude-code, none naming the client.
func TestSignInClients_ClaudeCodeFlow(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	pID, memberApp := f.joinProject(t, "alpha")
	var p models.Project
	require.NoError(t, f.db.First(&p, pID).Error)
	svc := services.NewSignInClientService(f.db)
	packs := services.NewPolicyPackService(f.db)
	publish := func(id string) {
		t.Helper()
		_, err := packs.Publish(id, []byte(`{"schema_version":1}`), 1)
		require.NoError(t, err)
	}
	for _, id := range []string{"acme-default", "acme-alpha"} {
		_, err := packs.Create(id, id, "")
		require.NoError(t, err)
		publish(id)
	}
	publish("acme-alpha")
	_, err := svc.AssignPolicy(models.AgentTypeClaudeCode, nil, "acme-default", "1")
	require.NoError(t, err)
	_, err = svc.AssignPolicy(models.AgentTypeClaudeCode, &p.ID, "acme-alpha", "2")
	require.NoError(t, err)
	ttl := 1800
	_, err = svc.Update(models.AgentTypeClaudeCode, services.SignInClientUpdate{TokenTTLSeconds: &ttl})
	require.NoError(t, err)

	code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{"surface": {"claude_code"}})
	require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
	w := performOAuthRequest(f.router, "POST", "/auth/device_decision",
		map[string]any{"user_code": start.UserCode, "decision": "approve"}, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}})
	require.Equal(t, http.StatusOK, status, body)
	var tok AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &tok))
	assert.Equal(t, 1800, tok.ExpiresIn, "the client's token lifetime")
	assert.Equal(t, "llm", tok.Scope)
	at := f.accessRow(t, tok.AccessToken)
	assert.Equal(t, models.AgentTypeClaudeCode, at.AgentType)
	require.NotNil(t, at.ProjectID)
	assert.Equal(t, p.ID, *at.ProjectID)
	require.NotNil(t, at.AppID)
	assert.Equal(t, memberApp, *at.AppID, "the user's App in the project (znqr.171)")
	assert.Equal(t, "acme-alpha", at.PolicyID, "the project's assignment overrides the Studio-wide one")
	assert.Equal(t, "2", at.PolicyVersion)
	assert.WithinDuration(t, time.Now().Add(30*time.Minute), at.ExpiresAt, time.Minute)

	// A refresh re-reads the assignment, which a publish moved along, and
	// keeps the project.
	publish("acme-alpha")
	status, body = f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}})
	require.Equal(t, http.StatusOK, status, body)
	var refreshed AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &refreshed))
	at = f.accessRow(t, refreshed.AccessToken)
	assert.Equal(t, "3", at.PolicyVersion)
	assert.Equal(t, p.ID, *at.ProjectID)
	assert.Equal(t, models.AgentTypeClaudeCode, at.AgentType)
	var rt models.RefreshToken
	require.NoError(t, f.db.Where("token_hash = ?", models.HashOAuthSecret(refreshed.RefreshToken)).First(&rt).Error)
	assert.Equal(t, "3", rt.PolicyVersion)

	// Removing the assignments leaves the next token without a policy.
	_, err = svc.RemovePolicy(models.AgentTypeClaudeCode, &p.ID)
	require.NoError(t, err)
	_, err = svc.RemovePolicy(models.AgentTypeClaudeCode, nil)
	require.NoError(t, err)
	status, body = f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshed.RefreshToken}})
	require.Equal(t, http.StatusOK, status, body)
	var third AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &third))
	at = f.accessRow(t, third.AccessToken)
	assert.Empty(t, at.PolicyID)

	// /logout: both tokens revoked, no client_id.
	status, body = f.postForm("/x/claude-code/oauth/revoke", url.Values{"token": {third.AccessToken}})
	require.Equal(t, http.StatusOK, status, body)
	status, body = f.postForm("/x/claude-code/oauth/revoke", url.Values{"token": {third.RefreshToken}, "token_type_hint": {"refresh_token"}})
	require.Equal(t, http.StatusOK, status, body)
	var n int64
	require.NoError(t, f.db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(third.AccessToken)).Count(&n).Error)
	assert.Zero(t, n)
	status, _ = f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {third.RefreshToken}})
	assert.Equal(t, http.StatusBadRequest, status)

	// Another path cannot use this client's tokens.
	status, _ = f.postForm("/x/codex/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}})
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = f.postForm("/x/grok-build/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}})
	assert.Equal(t, http.StatusBadRequest, status)
}

// Codex's PKCE login against /x/codex: consent binds the project.
func TestSignInClients_CodexAuthorizationCode(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	var ids []uint
	var memberApps []uint
	for _, name := range []string{"alpha", "beta"} {
		id, app := f.joinProject(t, name)
		ids = append(ids, id)
		memberApps = append(memberApps, app)
	}
	redirect := "http://127.0.0.1:43127/callback"
	q := url.Values{"response_type": {"code"}, "redirect_uri": {redirect}, "code_challenge": {testPKCEChallenge},
		"code_challenge_method": {"S256"}, "state": {"s"}}
	authorize := func() string {
		w := performOAuthRequest(f.router, "GET", "/x/codex/oauth/authorize?"+q.Encode(), nil, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		loc, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		return loc.Query().Get("auth_req_id")
	}
	reqID := authorize()
	w := performOAuthRequest(f.router, "GET", "/oauth/consent_details?auth_req_id="+url.QueryEscape(reqID), nil, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var details ConsentDetailsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &details))
	assert.Equal(t, models.AgentTypeCodex, details.AgentType)
	assert.True(t, details.ProjectRequired)
	assert.Len(t, details.Projects, 2)
	require.NotEmpty(t, details.AvailableApps)
	listed := func() []uint {
		w := performOAuthRequest(f.router, "GET", "/oauth/consent_details?auth_req_id="+url.QueryEscape(reqID), nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var d ConsentDetailsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))
		var ids []uint
		for _, a := range d.AvailableApps {
			ids = append(ids, a.ID)
		}
		return ids
	}
	require.Contains(t, listed(), f.appID)
	// zcgh: an agent's App is not offered for a sign-in.
	require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
		"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
	assert.NotContains(t, listed(), f.appID)
	require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
		"kind": models.AppKindApp, "agent_status": ""}).Error)

	submit := func(reqID string, projectID *uint) *url.URL {
		in := map[string]any{"auth_req_id": reqID, "decision": "approved"}
		if projectID != nil {
			in["project_id"] = *projectID
		}
		w := performOAuthRequest(f.router, "POST", "/oauth/submit_consent", in, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		u, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		return u
	}
	loc := submit(reqID, nil)
	assert.Equal(t, "invalid_request", loc.Query().Get("error"), "several projects: one must be chosen")
	assert.Equal(t, "s", loc.Query().Get("state"), "a refusal carries the state too")
	loc = submit(authorize(), &ids[1])
	code := loc.Query().Get("code")
	require.NotEmpty(t, code, loc.String())

	status, body := f.postForm("/x/codex/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {redirect}, "code_verifier": {testPKCEVerifier}})
	require.Equal(t, http.StatusOK, status, body)
	var tok AccessTokenResponse
	require.NoError(t, json.Unmarshal([]byte(body), &tok))
	at := f.accessRow(t, tok.AccessToken)
	assert.Equal(t, models.AgentTypeCodex, at.AgentType)
	require.NotNil(t, at.ProjectID)
	assert.Equal(t, ids[1], *at.ProjectID)
	require.NotNil(t, at.AppID)
	assert.Equal(t, memberApps[1], *at.AppID, "the user's App in the chosen project (znqr.171)")
	assert.Equal(t, models.DefaultSignInTokenTTLSeconds, tok.ExpiresIn)
}

// A sign-in token's project binding does not outlive the membership: a
// refresh by a current member rotates, one by a removed member (or of an
// archived project) is refused and revokes the token family.
func TestSignInClients_RefreshChecksProjectMembership(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	pID, memberApp := f.joinProject(t, "alpha")
	var p models.Project
	require.NoError(t, f.db.First(&p, pID).Error)
	var member models.ProjectMember
	require.NoError(t, f.db.Where("project_id = ? AND user_id = ?", pID, f.user.ID).First(&member).Error)

	signIn := func(t *testing.T) AccessTokenResponse {
		t.Helper()
		code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
		require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
		w := performOAuthRequest(f.router, "POST", "/auth/device_decision",
			map[string]any{"user_code": start.UserCode, "decision": "approve"}, nil)
		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}})
		require.Equal(t, http.StatusOK, status, body)
		var tok AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &tok))
		require.Equal(t, p.ID, *f.accessRow(t, tok.AccessToken).ProjectID)
		return tok
	}
	refresh := func(refreshToken string) (int, OAuthErrorResponse, AccessTokenResponse) {
		status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
		var oe OAuthErrorResponse
		var tok AccessTokenResponse
		_ = json.Unmarshal([]byte(body), &oe)
		_ = json.Unmarshal([]byte(body), &tok)
		return status, oe, tok
	}
	accessTokens := func(familyOf string) int64 {
		var at models.AccessToken
		require.NoError(t, f.db.Where("token = ?", models.HashOAuthSecret(familyOf)).First(&at).Error)
		var n int64
		require.NoError(t, f.db.Model(&models.AccessToken{}).Where("family_id = ?", at.FamilyID).Count(&n).Error)
		return n
	}
	setMember := func(status string) {
		require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("id = ?", member.ID).Update("status", status).Error)
	}

	t.Run("a current member refreshes", func(t *testing.T) {
		tok := signIn(t)
		status, oe, next := refresh(tok.RefreshToken)
		require.Equal(t, http.StatusOK, status, oe.ErrorDescription)
		assert.Equal(t, p.ID, *f.accessRow(t, next.AccessToken).ProjectID)
		// The refreshed token keeps the App (znqr.171).
		require.NotNil(t, f.accessRow(t, next.AccessToken).AppID)
		assert.Equal(t, memberApp, *f.accessRow(t, next.AccessToken).AppID)
		assert.Equal(t, models.DefaultSignInTokenTTLSeconds, next.ExpiresIn)

		// The answers name the user by an ID that stays, and says nothing about them.
		assert.Greater(t, len(tok.User), 40)
		assert.NotContains(t, tok.User, f.user.Email)
		assert.Equal(t, tok.User, next.User)
		assert.Equal(t, tok.User, signIn(t).User)
	})

	t.Run("a removed member is refused and the family revoked", func(t *testing.T) {
		tok := signIn(t)
		var family string
		{
			var at models.AccessToken
			require.NoError(t, f.db.Where("token = ?", models.HashOAuthSecret(tok.AccessToken)).First(&at).Error)
			family = at.FamilyID
		}
		require.EqualValues(t, 1, accessTokens(tok.AccessToken))
		setMember(models.ProjectMemberRemoved)

		status, oe, _ := refresh(tok.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error)
		var n int64
		require.NoError(t, f.db.Model(&models.AccessToken{}).Where("family_id = ?", family).Count(&n).Error)
		assert.Zero(t, n, "the family's access tokens are revoked")

		// Rejoining does not bring the revoked family back.
		setMember(models.ProjectMemberActive)
		status, oe, _ = refresh(tok.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error)
	})

	t.Run("an archived project is refused", func(t *testing.T) {
		tok := signIn(t)
		require.NoError(t, f.db.Model(&models.Project{}).Where("id = ?", p.ID).Update("status", models.ProjectStatusArchived).Error)
		t.Cleanup(func() {
			require.NoError(t, f.db.Model(&models.Project{}).Where("id = ?", p.ID).Update("status", models.ProjectStatusActive).Error)
		})
		status, oe, _ := refresh(tok.RefreshToken)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "invalid_grant", oe.Error)
	})

	t.Run("a token without a project is not checked", func(t *testing.T) {
		setMember(models.ProjectMemberRemoved)
		t.Cleanup(func() { setMember(models.ProjectMemberActive) })
		code, start, _ := f.startAt(t, "/x/codex/oauth/device_authorization", url.Values{})
		require.Equal(t, http.StatusOK, code)
		w := performOAuthRequest(f.router, "POST", "/auth/device_decision",
			map[string]any{"user_code": start.UserCode, "decision": "approve", "app_id": f.appID}, nil)
		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		status, body := f.postForm("/x/codex/oauth/token", url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}})
		require.Equal(t, http.StatusOK, status, body)
		var tok AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &tok))
		assert.Nil(t, f.accessRow(t, tok.AccessToken).ProjectID)
		status, body = f.postForm("/x/codex/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}})
		assert.Equal(t, http.StatusOK, status, body)
	})
}

// .174: a start interrupted after the self_registered column was added
// (before its backfill ran) leaves an ownerless client unmarked. The next
// start marks it, so the device grant still refuses it (fail closed).
func TestSignInClients_InterruptedStartStillRefusesOwnerlessClients(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	// The interrupted start: the column exists, the backfill did not run.
	require.NoError(t, f.db.Exec(`INSERT INTO o_auth_clients (created_at, updated_at, client_id, client_secret, client_name, redirect_uris,
		user_id, token_endpoint_auth_method, grant_types, self_registered) VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP,
		'dcr-before-2-4', '', 'Claude Code', 'http://127.0.0.1/callback', NULL, 'none', ?, false)`, services.DeviceCodeGrantType).Error)

	// The next start.
	require.NoError(t, models.InitModels(f.db))

	code, _, oe := f.start(t, url.Values{"client_id": {"dcr-before-2-4"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "unauthorized_client", oe.Error)
	code, _, _ = f.start(t, url.Values{"client_id": {"claude-code"}})
	assert.Equal(t, http.StatusOK, code, "the seeded sign-in clients stay provisioned")
}

// Approving a device code whose client cannot be read fails closed: the
// code stays pending rather than being approved without the sign-in
// binding (agent type, project).
func TestSignInClients_ApprovalFailsClosedWhenTheClientCannotBeRead(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
	require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
	require.NoError(t, f.db.Where("client_id = ?", models.SignInClientID(models.AgentTypeClaudeCode)).Delete(&models.OAuthClient{}).Error)

	w := performOAuthRequest(f.router, "POST", "/auth/device_decision",
		map[string]any{"user_code": start.UserCode, "decision": "approve", "app_id": f.appID}, nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	var row models.DeviceAuthorization
	require.NoError(t, f.db.Where("device_code_hash <> ''").Order("id DESC").First(&row).Error)
	assert.Equal(t, "pending", row.Status)
	assert.Nil(t, row.UserID)
	assert.Nil(t, row.AppID)
}

// TAS-84 znqr.171 (R13): a sign-in bound to a project uses the user's
// member App there, on the device page and the consent page alike. A
// different App named is refused (400, never swapped), as is a project
// membership without an App, and a sign-in bound to no project naming a
// member App.
func TestSignInClients_ApprovalUsesTheProjectsApp(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	alpha, alphaApp := f.joinProject(t, "alpha")

	deviceApprove := func(t *testing.T, appID *uint, projectID *uint) (int, string, string) {
		t.Helper()
		code, start, oe := f.startAt(t, "/x/claude-code/oauth/device_authorization", url.Values{})
		require.Equal(t, http.StatusOK, code, oe.ErrorDescription)
		in := map[string]any{"user_code": start.UserCode, "decision": "approve"}
		if appID != nil {
			in["app_id"] = *appID
		}
		if projectID != nil {
			in["project_id"] = *projectID
		}
		w := performOAuthRequest(f.router, "POST", "/auth/device_decision", in, nil)
		return w.Code, w.Body.String(), start.DeviceCode
	}
	tokenApp := func(t *testing.T, deviceCode string) uint {
		t.Helper()
		status, body := f.postForm("/x/claude-code/oauth/token", url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {deviceCode}})
		require.Equal(t, http.StatusOK, status, body)
		var tok AccessTokenResponse
		require.NoError(t, json.Unmarshal([]byte(body), &tok))
		at := f.accessRow(t, tok.AccessToken)
		require.NotNil(t, at.AppID)
		return *at.AppID
	}

	t.Run("device: no App named binds the project's", func(t *testing.T) {
		code, body, dc := deviceApprove(t, nil, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Equal(t, alphaApp, tokenApp(t, dc))
	})
	t.Run("device: the project's App named is accepted", func(t *testing.T) {
		code, body, dc := deviceApprove(t, &alphaApp, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Equal(t, alphaApp, tokenApp(t, dc))
	})
	t.Run("device: another App named is refused", func(t *testing.T) {
		code, body, _ := deviceApprove(t, &f.appID, nil)
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, models.ErrSignInAppNotProjects.Error())
	})
	t.Run("device: a membership without an App is refused", func(t *testing.T) {
		require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("project_id = ?", alpha).Update("app_id", nil).Error)
		t.Cleanup(func() {
			require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("project_id = ?", alpha).Update("app_id", alphaApp).Error)
		})
		code, body, _ := deviceApprove(t, nil, nil)
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, models.ErrSignInProjectApp.Error())
	})
	t.Run("device: an inactive project App is refused", func(t *testing.T) {
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", alphaApp).UpdateColumn("is_active", false).Error)
		t.Cleanup(func() {
			require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", alphaApp).UpdateColumn("is_active", true).Error)
		})
		code, body, _ := deviceApprove(t, nil, nil)
		assert.Equal(t, http.StatusBadRequest, code, body)
	})

	t.Run("consent: the project's App, and a different one refused", func(t *testing.T) {
		redirect := "http://127.0.0.1:43127/callback"
		q := url.Values{"response_type": {"code"}, "redirect_uri": {redirect}, "code_challenge": {testPKCEChallenge},
			"code_challenge_method": {"S256"}, "state": {"s"}}
		submit := func(appID uint) *url.URL {
			w := performOAuthRequest(f.router, "GET", "/x/codex/oauth/authorize?"+q.Encode(), nil, nil)
			require.Equal(t, http.StatusFound, w.Code, w.Body.String())
			loc, err := url.Parse(w.Header().Get("Location"))
			require.NoError(t, err)
			in := map[string]any{"auth_req_id": loc.Query().Get("auth_req_id"), "decision": "approved"}
			if appID != 0 {
				in["selected_app_id"] = appID
			}
			w = performOAuthRequest(f.router, "POST", "/oauth/submit_consent", in, nil)
			require.Equal(t, http.StatusFound, w.Code, w.Body.String())
			u, err := url.Parse(w.Header().Get("Location"))
			require.NoError(t, err)
			return u
		}
		loc := submit(f.appID)
		assert.Equal(t, "invalid_request", loc.Query().Get("error"))
		assert.Equal(t, models.ErrSignInAppNotProjects.Error(), loc.Query().Get("error_description"))
		assert.Equal(t, "s", loc.Query().Get("state"))

		loc = submit(0)
		code := loc.Query().Get("code")
		require.NotEmpty(t, code, loc.String())
		var ac models.AuthCode
		require.NoError(t, f.db.Order("id DESC").First(&ac).Error)
		require.NotNil(t, ac.AppID)
		assert.Equal(t, alphaApp, *ac.AppID)
	})

	t.Run("no project: a member App is refused, a standalone App accepted", func(t *testing.T) {
		require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("project_id = ?", alpha).Update("status", models.ProjectMemberRemoved).Error)
		t.Cleanup(func() {
			require.NoError(t, f.db.Model(&models.ProjectMember{}).Where("project_id = ?", alpha).Update("status", models.ProjectMemberActive).Error)
		})
		code, body, _ := deviceApprove(t, &alphaApp, nil)
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, models.ErrSignInMemberApp.Error())
		code, body, _ = deviceApprove(t, nil, nil)
		assert.Equal(t, http.StatusBadRequest, code, "an App must be chosen: %s", body)
		code, body, dc := deviceApprove(t, &f.appID, nil)
		require.Equal(t, http.StatusNoContent, code, body)
		assert.Equal(t, f.appID, tokenApp(t, dc))

		// zcgh: the user's own standalone agent App is refused.
		require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "owner_type": models.AppOwnerUser, "agent_status": models.AgentStatusActive}).Error)
		t.Cleanup(func() {
			require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).UpdateColumns(map[string]any{
				"kind": models.AppKindApp, "owner_type": models.AppOwnerUser, "agent_status": ""}).Error)
		})
		code, body, _ = deviceApprove(t, &f.appID, nil)
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, models.ErrSignInAgentApp.Error())
	})
}

// OpenCode asks for the metadata only where RFC 8414 puts it: after the
// well-known path, followed by the issuer's path. Studio answers there with
// and without its base path, and through the handler a host mounts.
func TestSignInClients_MetadataAtTheRFC8414Path(t *testing.T) {
	withDeviceGrant(t, true)
	const wellKnown = "/.well-known/oauth-authorization-server"
	frontend := fstest.MapFS{"index.html": {Data: []byte("<html><head></head><body>SPA</body></html>")}}
	for _, base := range []string{"", "/ai-studio"} {
		t.Run("base path "+base, func(t *testing.T) {
			conf := config.Get("")
			prev := conf.BasePath
			conf.BasePath = base
			t.Cleanup(func() { conf.BasePath = prev })
			db := apitest.SetupTestDB(t)
			require.NoError(t, models.EnsureSignInClients(db))
			service := apitest.SetupTestService(db)
			authConfig := apitest.SetupTestAuthConfig(db, service)
			a := NewAPI(service, true, apitest.SetupTestAuthService(db, service), authConfig, nil, frontend, nil)
			get := func(h http.Handler, path string) (int, OAuthServerMetadata, string) {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				var md OAuthServerMetadata
				_ = json.Unmarshal(w.Body.Bytes(), &md)
				return w.Code, md, w.Body.String()
			}
			status, want, body := get(a.Handler(), base+"/x/opencode"+wellKnown)
			require.Equal(t, http.StatusOK, status, body)
			require.True(t, strings.HasSuffix(want.Issuer, base+"/x/opencode"), want.Issuer)

			for name, h := range map[string]http.Handler{"Studio": a.Handler(), "mounted by a host": a.OAuthMetadataHandler()} {
				for _, path := range []string{wellKnown + base + "/x/", wellKnown + "/x/"} {
					status, md, body := get(h, path+"opencode")
					assert.Equal(t, http.StatusOK, status, "%s: %s: %s", name, path, body)
					assert.Equal(t, want, md, "%s: %s", name, path)
					status, _, body = get(h, path+"nope")
					assert.Equal(t, http.StatusNotFound, status, "%s: %s", name, path)
					assert.Contains(t, body, "Unknown agent type", "%s: %s", name, path)
				}
				status, md, body := get(h, wellKnown+base)
				assert.Equal(t, http.StatusOK, status, "%s: %s", name, body)
				assert.True(t, strings.HasSuffix(md.TokenEndpoint, base+"/oauth/token"), "Studio's own: %s", md.TokenEndpoint)
			}

			// As under /x/: a removed client is a 403, the Community Edition a 402.
			require.NoError(t, db.Where("agent_type = ?", models.AgentTypeOpenCode).Delete(&models.OAuthClient{}).Error)
			status, _, body = get(a.Handler(), wellKnown+base+"/x/opencode")
			assert.Equal(t, http.StatusForbidden, status, body)
			withDeviceGrant(t, false)
			status, _, body = get(a.Handler(), wellKnown+base+"/x/codex")
			assert.Equal(t, http.StatusPaymentRequired, status, body)
			withDeviceGrant(t, true)
		})
	}
}
