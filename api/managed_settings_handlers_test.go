package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const managedSettingsPath = "/x/claude-code/managed/settings"

type settingsFixture struct {
	*deviceFixture
	packs *services.PolicyPackService
}

func newSettingsFixture(t *testing.T) *settingsFixture {
	t.Helper()
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	require.NoError(t, models.EnsureAgentTypes(f.db))
	return &settingsFixture{f, services.NewPolicyPackService(f.db)}
}

// signIn issues a sign-in token.
func (f *settingsFixture) signIn(t *testing.T, agentType string, projectID *uint, ttl time.Duration) string {
	t.Helper()
	_, token, err := services.NewAccessTokenService(f.db).CreateAccessToken(services.CreateAccessTokenArgs{
		ClientID: models.SignInClientID(agentType), UserID: f.user.ID, Scope: models.SignInScope, ExpiresIn: ttl, AppID: &f.appID,
		SignIn: models.SignInBinding{AgentType: agentType, ProjectID: projectID},
	})
	require.NoError(t, err)
	return token
}

// publish publishes a policy that denies a command as a version of pack id.
func (f *settingsFixture) publish(t *testing.T, id, command string) {
	t.Helper()
	if _, err := f.packs.Get(id); err != nil {
		_, err = f.packs.Create(id, id, "")
		require.NoError(t, err)
	}
	_, err := f.packs.Publish(id, []byte(`{"schema_version":1,"permissions":{"deny":["shell:`+command+`"]}}`), f.user.ID)
	require.NoError(t, err)
}

func (f *settingsFixture) assign(t *testing.T, projectID *uint, packID string) *models.AgentPolicyAssignment {
	t.Helper()
	a, err := f.packs.Assign(models.AgentTypeClaudeCode, projectID, packID)
	require.NoError(t, err)
	return a
}

func (f *settingsFixture) unassign(t *testing.T, id uint) {
	t.Helper()
	_, err := f.packs.Unassign(id)
	require.NoError(t, err)
}

func (f *settingsFixture) get(path, token, etag string) *httptest.ResponseRecorder {
	headers := map[string]string{}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	if etag != "" {
		headers["If-None-Match"] = etag
	}
	return performOAuthRequest(f.router, "GET", path, nil, headers)
}

// denied returns the first denied rule in a 200 answer.
func denied(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out struct {
		UUID, Checksum string
		Settings       struct{ Permissions struct{ Deny []string } }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	assert.NotEmpty(t, out.UUID)
	assert.Equal(t, `"`+out.Checksum+`"`, w.Header().Get("ETag"))
	require.NotEmpty(t, out.Settings.Permissions.Deny)
	return out.Settings.Permissions.Deny[0]
}

func TestManagedSettings_ServesTheAssignedPack(t *testing.T) {
	f := newSettingsFixture(t)
	f.publish(t, "general", "general *")
	f.publish(t, "special", "special *")
	project, _ := f.joinProject(t, "alpha")
	outside, inside := f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour), f.signIn(t, models.AgentTypeClaudeCode, &project, time.Hour)

	w := f.get(managedSettingsPath, outside, "")
	assert.Equal(t, http.StatusNoContent, w.Code, "none is assigned")
	assert.Empty(t, w.Body.String())

	// The token was issued before any of this: the assignment is looked up now.
	f.assign(t, nil, "general")
	special := f.assign(t, &project, "special")
	assert.Equal(t, "Bash(general *)", denied(t, f.get(managedSettingsPath, outside, "")))
	w = f.get(managedSettingsPath, inside, "")
	assert.Equal(t, "Bash(special *)", denied(t, w))

	// The tag is the hash of the settings as the client computes it.
	var body struct{ Settings map[string]any }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	canonical, err := json.Marshal(body.Settings)
	require.NoError(t, err)
	sum := sha256.Sum256(canonical)
	etag := w.Header().Get("ETag")
	assert.Equal(t, `"sha256:`+hex.EncodeToString(sum[:])+`"`, etag)
	w = f.get(managedSettingsPath, inside, etag)
	assert.Equal(t, http.StatusNotModified, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Equal(t, etag, w.Header().Get("ETag"))

	f.publish(t, "special", "newer *")
	w = f.get(managedSettingsPath, inside, etag)
	assert.Equal(t, "Bash(newer *)", denied(t, w), "a new version")
	assert.NotEqual(t, etag, w.Header().Get("ETag"))
	_, err = f.packs.Rollback("special", "1")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotModified, f.get(managedSettingsPath, inside, etag).Code, "and back")

	f.unassign(t, special.ID)
	assert.Equal(t, "Bash(general *)", denied(t, f.get(managedSettingsPath, inside, etag)))
}

// Two projects at one URL each get their own pack, whichever asks first, and
// another assignment shows at the next request.
func TestManagedSettings_TwoProjects(t *testing.T) {
	f := newSettingsFixture(t)
	for _, id := range []string{"a", "b", "c"} {
		f.publish(t, id, id+" *")
	}
	one, _ := f.joinProject(t, "one")
	two, _ := f.joinProject(t, "two")
	inOne, inTwo := f.signIn(t, models.AgentTypeClaudeCode, &one, time.Hour), f.signIn(t, models.AgentTypeClaudeCode, &two, time.Hour)
	f.assign(t, &one, "a")
	f.assign(t, &two, "b")
	for range 2 { // compiled, then from the cache
		assert.Equal(t, "Bash(a *)", denied(t, f.get(managedSettingsPath, inOne, "")))
		assert.Equal(t, "Bash(b *)", denied(t, f.get(managedSettingsPath, inTwo, "")))
	}
	etag := f.get(managedSettingsPath, inOne, "").Header().Get("ETag")
	f.assign(t, &one, "c")
	assert.Equal(t, "Bash(c *)", denied(t, f.get(managedSettingsPath, inOne, etag)))
	assert.Equal(t, "Bash(b *)", denied(t, f.get(managedSettingsPath, inTwo, "")))
	f.assign(t, &one, "b")
	assert.Equal(t, "Bash(b *)", denied(t, f.get(managedSettingsPath, inOne, etag)), "the same pack as the other project")
}

func TestManagedSettings_Token(t *testing.T) {
	f := newSettingsFixture(t)
	valid := f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour)
	_, plain, err := services.NewAccessTokenService(f.db).CreateAccessToken(services.CreateAccessTokenArgs{
		ClientID: f.client.ClientID, UserID: f.user.ID, Scope: "mcp", ExpiresIn: time.Hour, AppID: &f.appID})
	require.NoError(t, err)
	// Nothing is assigned, so a token that passes gets 204.
	require.Equal(t, http.StatusNoContent, f.get(managedSettingsPath, valid, "").Code)
	unauthorized := func(token, why string) {
		w := f.get(managedSettingsPath, token, "")
		assert.Equal(t, http.StatusUnauthorized, w.Code, why)
		assert.Contains(t, w.Header().Get("WWW-Authenticate"), "invalid_token", why)
	}
	unauthorized("", "none")
	unauthorized("nope", "unknown")
	unauthorized(plain, "not from a sign-in client")
	unauthorized(f.signIn(t, models.AgentTypeCodex, nil, time.Hour), "another agent type's")
	unauthorized(f.signIn(t, models.AgentTypeClaudeCode, nil, -time.Minute), "expired")
	w := performOAuthRequest(f.router, "GET", managedSettingsPath, nil, map[string]string{"Authorization": "Basic " + valid})
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", true).Error)
	unauthorized(valid, "a disabled user's")
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", false).Error)
	require.Equal(t, http.StatusNoContent, f.get(managedSettingsPath, valid, "").Code)
	_, err = services.NewOAuthTokenService(f.db, time.Hour, time.Hour).RevokeUser(f.user.ID)
	require.NoError(t, err)
	unauthorized(valid, "revoked")

	project, _ := f.joinProject(t, "alpha")
	inProject := f.signIn(t, models.AgentTypeClaudeCode, &project, time.Hour)
	require.Equal(t, http.StatusNoContent, f.get(managedSettingsPath, inProject, "").Code)
	require.NoError(t, f.db.Exec("DELETE FROM project_members WHERE project_id = ?", project).Error)
	unauthorized(inProject, "for a project that the user has left")

	valid = f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour)
	require.NoError(t, f.db.Delete(&models.User{}, f.user.ID).Error)
	unauthorized(valid, "a deleted user's")
}

// Claude Code runs without a policy on 204 and 404, so nothing that goes
// wrong may give one of them.
func TestManagedSettings_FailsClosed(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, f *settingsFixture){
		"the pack does not exist": func(t *testing.T, f *settingsFixture) {
			require.NoError(t, f.db.Model(&models.AgentPolicyAssignment{}).Where("1 = 1").Update("pack_id", "gone").Error)
		},
		"the pack has no published version": func(t *testing.T, f *settingsFixture) {
			require.NoError(t, f.db.Model(&models.PolicyPack{}).Where("id = ?", "p").Update("current_version", "").Error)
		},
		"the version is not a policy": func(t *testing.T, f *settingsFixture) {
			require.NoError(t, f.db.Exec("UPDATE policy_pack_versions SET content = '{}'").Error)
		},
		"no token lookup":      dropTable("access_tokens"),
		"no user lookup":       dropTable("users"),
		"no member lookup":     dropTable("project_members"),
		"no assignment lookup": dropTable("agent_policy_assignments"),
		"no version lookup":    dropTable("policy_pack_versions"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettingsFixture(t)
			project, _ := f.joinProject(t, "alpha")
			token := f.signIn(t, models.AgentTypeClaudeCode, &project, time.Hour)
			f.publish(t, "p", "x *")
			f.assign(t, nil, "p")
			breakIt(t, f)
			w := f.get(managedSettingsPath, token, "")
			assert.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "server_error")
		})
	}
}

func dropTable(name string) func(*testing.T, *settingsFixture) {
	return func(t *testing.T, f *settingsFixture) { require.NoError(t, f.db.Exec("DROP TABLE "+name).Error) }
}

func TestManagedSettings_OtherPaths(t *testing.T) {
	f := newSettingsFixture(t)
	for _, agentType := range models.SignInAgentTypes {
		if agentType != models.AgentTypeClaudeCode {
			path := signInPath(agentType, "/managed/settings")
			assert.Equal(t, http.StatusForbidden, f.get(path, f.signIn(t, agentType, nil, time.Hour), "").Code, path)
		}
	}
	withDeviceGrant(t, false)
	assert.Equal(t, http.StatusPaymentRequired, f.get(managedSettingsPath, "x", "").Code, "Community Edition")
}

// The other tests build their own router. Without the route in Studio's, the
// client gets a page or a 404, and a 404 clears its policy.
func TestManagedSettings_Route(t *testing.T) {
	withDeviceGrant(t, true)
	a, db := setupTestAPI(t)
	require.NoError(t, models.EnsureSignInClients(db))
	w := performRequest(a.router, "GET", managedSettingsPath, nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "invalid_token")
}

// The route has a limit per IP of its own: many starts in an office do not
// keep its users from signing in.
func TestManagedSettings_LimitPerIP(t *testing.T) {
	withDeviceGrant(t, true)
	a, db := setupTestAPI(t)
	require.NoError(t, models.EnsureSignInClients(db))
	_, err := a.authThrottle.count(t.Context(), limitSettingsPerIP, "ip:10.9.0.1", limitSettingsPerIP.Max-1)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, authRequest(a.router, "GET", managedSettingsPath, "10.9.0.1", nil).Code, "the last one within the limit")
	assert.Equal(t, http.StatusTooManyRequests, authRequest(a.router, "GET", managedSettingsPath, "10.9.0.1", nil).Code)
	assert.Equal(t, http.StatusUnauthorized, authRequest(a.router, "GET", managedSettingsPath, "10.9.0.2", nil).Code, "another IP")
	assert.NotEqual(t, http.StatusTooManyRequests, authRequest(a.router, "POST", "/x/claude-code/oauth/token", "10.9.0.1", nil).Code, "signing in")
}
