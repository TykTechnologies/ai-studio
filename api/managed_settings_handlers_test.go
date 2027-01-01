package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const (
	managedSettingsPath = "/x/claude-code/managed/settings"
	codexBundlePath     = "/x/codex/codex/config/bundle"
	policyHelperPath    = "/x/claude-code/policy"
	emptyCodexBundle    = `{"config_toml":{"enterprise_managed":[]},"requirements_toml":{"enterprise_managed":[]}}`
)

// settingsEndpoints are the endpoints, with what a signed-in agent gets when
// no policy is assigned, when it cannot be loaded and when it cannot be put in
// the agent's settings.
var settingsEndpoints = []struct {
	agentType, path                    string
	noPolicy, unavailable, notServable int
}{
	{models.AgentTypeClaudeCode, managedSettingsPath, http.StatusNoContent, http.StatusInternalServerError, http.StatusInternalServerError},
	{models.AgentTypeCodex, codexBundlePath, http.StatusOK, http.StatusInternalServerError, http.StatusInternalServerError},
	{models.AgentTypeClaudeCode, policyHelperPath, http.StatusNoContent, http.StatusServiceUnavailable, http.StatusUnprocessableEntity},
}

type settingsFixture struct {
	*deviceFixture
	packs *services.PolicyPackService
}

func newSettingsFixture(t *testing.T) *settingsFixture {
	t.Helper()
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	require.NoError(t, models.EnsureAgentTypes(f.db))
	// Codex's settings are only served over https.
	conf := config.Get("")
	before := conf.AuthServerURL
	conf.AuthServerURL = "https://studio.example.com"
	t.Cleanup(func() { conf.AuthServerURL = before })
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
	return f.assignTo(t, models.AgentTypeClaudeCode, projectID, packID)
}

func (f *settingsFixture) assignTo(t *testing.T, agentType string, projectID *uint, packID string) *models.AgentPolicyAssignment {
	t.Helper()
	a, err := f.packs.Assign(agentType, projectID, packID, agentType)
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
	_, _, err = f.packs.Rollback("special", "1", 1)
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
	for _, e := range settingsEndpoints {
		t.Run(e.path, func(t *testing.T) { testManagedSettingsToken(t, e.agentType, e.path, e.noPolicy) })
	}
}

func testManagedSettingsToken(t *testing.T, agentType, path string, noPolicy int) {
	other := models.AgentTypeOpenCode
	f := newSettingsFixture(t)
	valid := f.signIn(t, agentType, nil, time.Hour)
	_, plain, err := services.NewAccessTokenService(f.db).CreateAccessToken(services.CreateAccessTokenArgs{
		ClientID: f.client.ClientID, UserID: f.user.ID, Scope: "mcp", ExpiresIn: time.Hour, AppID: &f.appID})
	require.NoError(t, err)
	// Nothing is assigned, so a token that passes gets that answer.
	require.Equal(t, noPolicy, f.get(path, valid, "").Code)
	unauthorized := func(token, why string) {
		w := f.get(path, token, "")
		assert.Equal(t, http.StatusUnauthorized, w.Code, why)
		assert.Contains(t, w.Header().Get("WWW-Authenticate"), "invalid_token", why)
	}
	unauthorized("", "none")
	unauthorized("nope", "unknown")
	unauthorized(plain, "not from a sign-in client")
	unauthorized(f.signIn(t, other, nil, time.Hour), "another agent type's")
	unauthorized(f.signIn(t, agentType, nil, -time.Minute), "expired")
	w := performOAuthRequest(f.router, "GET", path, nil, map[string]string{"Authorization": "Basic " + valid})
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", true).Error)
	unauthorized(valid, "a disabled user's")
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", false).Error)
	require.Equal(t, noPolicy, f.get(path, valid, "").Code)
	_, err = services.NewOAuthTokenService(f.db, time.Hour, time.Hour).RevokeUser(f.user.ID)
	require.NoError(t, err)
	unauthorized(valid, "revoked")

	project, _ := f.joinProject(t, "alpha")
	inProject := f.signIn(t, agentType, &project, time.Hour)
	require.Equal(t, noPolicy, f.get(path, inProject, "").Code)
	require.NoError(t, f.db.Exec("DELETE FROM project_members WHERE project_id = ?", project).Error)
	unauthorized(inProject, "for a project that the user has left")

	valid = f.signIn(t, agentType, nil, time.Hour)
	require.NoError(t, f.db.Delete(&models.User{}, f.user.ID).Error)
	unauthorized(valid, "a deleted user's")
}

// Claude Code runs without a policy on 204 and 404, and Codex on an empty
// bundle, so nothing that goes wrong may give one of them.
func TestManagedSettings_FailsClosed(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, f *settingsFixture){
		"nothing is wrong": nil,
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
		for _, e := range settingsEndpoints {
			t.Run(name+e.path, func(t *testing.T) {
				f := newSettingsFixture(t)
				project, _ := f.joinProject(t, "alpha")
				token := f.signIn(t, e.agentType, &project, time.Hour)
				f.publish(t, "p", "x *")
				f.assignTo(t, e.agentType, nil, "p")
				if breakIt == nil {
					assert.Equal(t, http.StatusOK, f.get(e.path, token, "").Code)
					return
				}
				breakIt(t, f)
				w := f.get(e.path, token, "")
				want := e.unavailable
				if name == "the version is not a policy" {
					want = e.notServable
				}
				assert.Equal(t, want, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), `"error":`)
			})
		}
	}
}

func dropTable(name string) func(*testing.T, *settingsFixture) {
	return func(t *testing.T, f *settingsFixture) { require.NoError(t, f.db.Exec("DROP TABLE "+name).Error) }
}

func TestManagedSettings_OtherPaths(t *testing.T) {
	f := newSettingsFixture(t)
	for _, e := range settingsEndpoints {
		suffix := strings.TrimPrefix(e.path, signInPath(e.agentType, ""))
		for _, agentType := range models.SignInAgentTypes {
			if agentType != e.agentType {
				path := signInPath(agentType, suffix)
				assert.Equal(t, http.StatusForbidden, f.get(path, f.signIn(t, agentType, nil, time.Hour), "").Code, path)
			}
		}
	}
	// A token works only on the path of its own agent type.
	for _, e := range settingsEndpoints {
		for _, agentType := range models.SignInAgentTypes {
			if agentType != e.agentType {
				assert.Equal(t, http.StatusUnauthorized, f.get(e.path, f.signIn(t, agentType, nil, time.Hour), "").Code, "%s: %s", e.path, agentType)
			}
		}
	}
	withDeviceGrant(t, false)
	for _, e := range settingsEndpoints {
		assert.Equal(t, http.StatusPaymentRequired, f.get(e.path, "x", "").Code, "Community Edition")
	}
}

// The other tests build their own router. Without the route in Studio's, the
// client gets a page or a 404: Claude Code then clears its policy, and Codex
// does not start.
func TestManagedSettings_Route(t *testing.T) {
	withDeviceGrant(t, true)
	a, db := setupTestAPI(t)
	require.NoError(t, models.EnsureSignInClients(db))
	for _, e := range settingsEndpoints {
		w := performRequest(a.router, "GET", e.path, nil)
		assert.Equal(t, http.StatusUnauthorized, w.Code, e.path)
		assert.Contains(t, w.Body.String(), "invalid_token", e.path)
	}
}

// bundled returns the served requirements and configuration in a 200 answer.
func bundled(t *testing.T, w *httptest.ResponseRecorder) (requirements, configuration, source string) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Empty(t, w.Header().Get("ETag"))
	type part struct {
		Managed []struct{ ID, Name, Contents string } `json:"enterprise_managed"`
	}
	var out struct {
		Config       part `json:"config_toml"`
		Requirements part `json:"requirements_toml"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	for _, p := range out.Requirements.Managed {
		requirements, source = requirements+p.Contents, p.ID
	}
	for _, p := range out.Config.Managed {
		configuration, source = configuration+p.Contents, p.ID
	}
	return requirements, configuration, source
}

func TestCodexConfigBundle(t *testing.T) {
	f := newSettingsFixture(t)
	publish := func(id, model string) {
		t.Helper()
		if _, err := f.packs.Get(id); err != nil {
			_, err = f.packs.Create(id, id, "")
			require.NoError(t, err)
		}
		_, err := f.packs.Publish(id, []byte(`{"schema_version":1,"models":{"default":"`+model+`"}}`), f.user.ID)
		require.NoError(t, err)
	}
	publish("general", "model-a")
	publish("special", "model-b")
	project, _ := f.joinProject(t, "alpha")
	outside, inside := f.signIn(t, models.AgentTypeCodex, nil, time.Hour), f.signIn(t, models.AgentTypeCodex, &project, time.Hour)
	serves := func(token, model, source string) {
		t.Helper()
		requirements, configuration, id := bundled(t, f.get(codexBundlePath, token, ""))
		assert.Empty(t, requirements)
		assert.Equal(t, "model = '"+model+"'\n", configuration)
		assert.Equal(t, source, id)
	}

	assert.Equal(t, "private, no-store", f.get(codexBundlePath, outside, "").Header().Get("Cache-Control"))
	f.assign(t, nil, "general") // for Claude Code
	assert.Equal(t, emptyCodexBundle, f.get(codexBundlePath, outside, "").Body.String(), "none is assigned")

	// A policy whose settings for Codex are all on the machine is not "none".
	_, err := f.packs.Create("machine", "machine", "")
	require.NoError(t, err)
	_, err = f.packs.Publish("machine", []byte(`{"schema_version":1,"gateway":{"base_urls":{"openai_responses":"https://gw.example.com/v1"}},"credential":{"mode":"gateway_login"}}`), f.user.ID)
	require.NoError(t, err)
	f.assignTo(t, models.AgentTypeCodex, nil, "machine")
	requirements, configuration, source := bundled(t, f.get(codexBundlePath, outside, ""))
	assert.Empty(t, requirements)
	assert.Equal(t, "# This policy has no settings to serve.\n", configuration)
	assert.Equal(t, "machine@1", source)

	// The token was issued before any of this: the assignment is looked up now.
	f.assignTo(t, models.AgentTypeCodex, nil, "general")
	special := f.assignTo(t, models.AgentTypeCodex, &project, "special")
	serves(outside, "model-a", "general@1")
	serves(inside, "model-b", "special@1")
	publish("special", "model-c")
	serves(inside, "model-c", "special@2")
	_, _, err = f.packs.Rollback("special", "1", 1)
	require.NoError(t, err)
	serves(inside, "model-b", "special@1")

	// Another project at the same URL has its own pack, and another
	// assignment shows at the next request.
	publish("third", "model-d")
	other, _ := f.joinProject(t, "beta")
	inOther := f.signIn(t, models.AgentTypeCodex, &other, time.Hour)
	f.assignTo(t, models.AgentTypeCodex, &other, "third")
	for range 2 {
		serves(inside, "model-b", "special@1")
		serves(inOther, "model-d", "third@1")
	}
	f.assignTo(t, models.AgentTypeCodex, &other, "special")
	serves(inOther, "model-b", "special@1")

	f.unassign(t, special.ID)
	serves(inside, "model-a", "general@1")
	serves(inOther, "model-b", "special@1")
	assert.Equal(t, "Bash(x *)", func() string {
		f.publish(t, "general", "x *")
		return denied(t, f.get(managedSettingsPath, f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour), ""))
	}(), "one pack, compiled for each agent")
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
	assert.Equal(t, http.StatusTooManyRequests, authRequest(a.router, "GET", codexBundlePath, "10.9.0.1", nil).Code, "Codex counts too")
	assert.Equal(t, http.StatusTooManyRequests, authRequest(a.router, "GET", policyHelperPath, "10.9.0.1", nil).Code, "and tyk-ai policy")
	assert.NotEqual(t, http.StatusTooManyRequests, authRequest(a.router, "POST", "/x/claude-code/oauth/token", "10.9.0.1", nil).Code, "signing in")
}

// The policy helper gets the machine's own settings: with the token helper and
// the project, which served settings do not have.
func TestPolicyHelperEndpoint(t *testing.T) {
	f := newSettingsFixture(t)
	project, _ := f.joinProject(t, "alpha")
	require.NoError(t, f.db.Model(&models.Project{}).Where("id = ?", project).Update("budget_code", "ALPHA-1").Error)
	_, err := f.packs.Create("p", "P", "")
	require.NoError(t, err)
	_, err = f.packs.Publish("p", []byte(`{"schema_version":1,"gateway":{"base_urls":{"anthropic":"https://gw.example.com/llm/a"}},"credential":{"mode":"helper"},
		"permissions":{"deny":["shell:word:x","shell:rm *","shell:a & <b> *"]},"headers":{"project":true}}`), f.user.ID)
	require.NoError(t, err)
	f.assign(t, nil, "p")

	get := func(token string) (out struct {
		PackID      string `json:"pack_id"`
		PackVersion string `json:"pack_version"`
		Settings    struct {
			APIKeyHelper     string            `json:"apiKeyHelper"`
			ForceLoginMethod string            `json:"forceLoginMethod"`
			Env              map[string]string `json:"env"`
			Permissions      struct{ Deny []string }
		}
		Warnings []struct{ Field, Message string }
	}, etag string) {
		t.Helper()
		w := f.get(policyHelperPath, token, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
		return out, w.Header().Get("ETag")
	}
	outside, inside := f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour), f.signIn(t, models.AgentTypeClaudeCode, &project, time.Hour)
	got, etag := get(inside)
	assert.Equal(t, "p", got.PackID)
	assert.Equal(t, "1", got.PackVersion)
	assert.Contains(t, got.Settings.APIKeyHelper, "tyk-ai token --agent claude-code --studio \"https://studio.example.com\"")
	assert.Empty(t, got.Settings.ForceLoginMethod)
	assert.Equal(t, "https://gw.example.com/llm/a", got.Settings.Env["ANTHROPIC_BASE_URL"])
	assert.Contains(t, got.Settings.Env["ANTHROPIC_CUSTOM_HEADERS"], "ALPHA-1")
	assert.Contains(t, got.Settings.Permissions.Deny, "Bash(rm *)")
	assert.True(t, slices.ContainsFunc(got.Warnings, func(w struct{ Field, Message string }) bool {
		return w.Field == "permissions.deny" && strings.Contains(w.Message, "does not apply here as it is written")
	}), "%v", got.Warnings)
	assert.NotContains(t, fmt.Sprint(got.Warnings), "word:x", "users cannot read the policy")

	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	assert.Contains(t, f.get(policyHelperPath, inside, "").Body.String(), "Bash(a & <b> *)", "without escapes for HTML")
	assert.Contains(t, log.String(), "checksum="+strings.Trim(etag, `"`), "the log has the tag")

	other, otherTag := get(outside)
	assert.NotContains(t, other.Settings.Env["ANTHROPIC_CUSTOM_HEADERS"], "ALPHA-1", "another project's")
	assert.NotEqual(t, etag, otherTag)

	w := f.get(policyHelperPath, inside, etag)
	assert.Equal(t, http.StatusNotModified, w.Code)
	assert.Empty(t, w.Body.String())
	f.publish(t, "p", "new *")
	assert.Equal(t, http.StatusOK, f.get(policyHelperPath, inside, etag).Code)

	// The other channel is as it was.
	assert.Equal(t, "Bash(new *)", denied(t, f.get(managedSettingsPath, inside, "")))
}
