// tests/integration/sign_in_token_llm_test.go
//
// TAS-84 znqr.33 (R13): a coding agent's sign-in token (scope llm, bound to
// its agent type and policy pack) calls an LLM through the assembled
// Microgateway, for the App it was approved for, and the edge's analytics
// record the user, the agent type and the policy. An MCP token, and an llm
// token without a binding, are refused there. When the user is disabled,
// Studio revokes the user's tokens and raises oauth.tokens.revoked
// (services.UserService, covered on the hub); the edge deletes the token on
// that event and refuses it from the next request.
package integration

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	signInUserID = 42
	mcpOnlyToken = "mcpat_5160000000000000000000000000000000000000000000000000000000000002"
	unboundToken = "mcpat_5160000000000000000000000000000000000000000000000000000000000003"
)

func edgeTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", sum[:])
}

func TestEdge_SignInTokenOnLLMRoutes(t *testing.T) {
	var db *gorm.DB
	var appID uint
	// A new token for each run: the test revokes it, which is final for the
	// process, so with -count a fixed one would be refused.
	signInToken := fmt.Sprintf("mcpat_%064x", time.Now().UnixNano())
	clientID := models.SignInClientID(models.AgentTypeClaudeCode)
	baseURL, _ := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, _ *mgwdb.LLM, app *mgwdb.App) {
		db, appID = d, app.ID
		// The App the user picked at approval is the user's own.
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "Claude Code", UserID: signInUserID, Scope: "llm"}).Error)
		token := func(raw, scope string, b mgwdb.SignInBindingEdge) {
			require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(raw), TokenEncrypted: "x", ClientID: clientID,
				UserID: signInUserID, AppID: app.ID, Scope: scope, ExpiresAt: time.Now().Add(time.Hour), SignIn: b}).Error)
		}
		token(signInToken, "llm", mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode, PolicyID: "eng-default", PolicyVersion: "7"})
		token(mcpOnlyToken, "mcp", mgwdb.SignInBindingEdge{})
		token(unboundToken, "llm", mgwdb.SignInBindingEdge{})
	})
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`

	llm := baseURL + "/llm/call/mock-openai/v1/chat/completions"
	status, body := gatewayPost(t, llm, signInToken, chat)
	require.Equal(t, http.StatusOK, status, "%s", body)

	// Only the first request's analytics are checked: in this harness a
	// later request's event is often not written, with an app key as well
	// (midsommar-clean-9x8s). The proxy's tests check every route's.
	var events []mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		events = nil
		return db.Where("app_id = ?", appID).Find(&events).Error == nil && len(events) > 0
	}, 10*time.Second, 50*time.Millisecond, "the edge recorded no analytics for the sign-in token")
	for _, e := range events {
		require.NotNil(t, e.IdentityUserID)
		assert.EqualValues(t, signInUserID, *e.IdentityUserID, "the user is the subject")
		assert.Equal(t, string(authidentity.VerificationVerified), e.SubjectVerification)
		assert.Equal(t, string(authidentity.CredentialOAuthOpaque), e.CredentialType)
		assert.Equal(t, clientID, e.ClientID)
		assert.Equal(t, models.AgentTypeClaudeCode, e.AgentTypeID)
		assert.Equal(t, string(authidentity.AgentTypeToken), e.AgentTypeSource)
		assert.Equal(t, "eng-default", e.ManagedPolicyID)
		assert.Equal(t, "7", e.ManagedPolicyVersion)
		assert.Equal(t, string(authidentity.VerificationVerified), e.ManagedPolicyVerification)
	}

	// The bridge route serves it too.
	status, body = gatewayPost(t, baseURL+"/ai/mock-openai/v1/chat/completions", signInToken, chat)
	require.Equal(t, http.StatusOK, status, "/ai/: %s", body)

	status, body = gatewayPost(t, llm, mcpOnlyToken, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "an MCP token on an LLM route: %s", body)
	status, body = gatewayPost(t, llm, unboundToken, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "an llm token without a sign-in binding: %s", body)
	status, body = gatewayPost(t, baseURL+"/llm/call/hidden-llm/v1/chat/completions", signInToken, chat)
	assert.Equal(t, http.StatusForbidden, status, "an LLM the App does not hold: %s", body)

	// The user is disabled in Studio: oauth.tokens.revoked reaches the edge.
	payload, err := json.Marshal(eventbridge.OAuthTokensRevoked{Hashes: []string{edgeTokenHash(signInToken)}})
	require.NoError(t, err)
	services.OAuthTokensRevokedHandler(db)(eventbridge.Event{ID: "user-disabled", Payload: payload})
	status, body = gatewayPost(t, llm, signInToken, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "the revoked token: %s", body)
}

// TAS-84 znqr.171: the edge checks a sign-in token's project binding
// against the App as the hub does: bound to a project, only its user's
// member App there; bound to none, never a member App.
func TestEdge_SignInTokenProjectBinding(t *testing.T) {
	const (
		project         = 9
		onMemberApp     = "mcpat_5170000000000000000000000000000000000000000000000000000000000001"
		onStandaloneApp = "mcpat_5170000000000000000000000000000000000000000000000000000000000002"
		noProjectMember = "mcpat_5170000000000000000000000000000000000000000000000000000000000003"
		onAgentApp      = "mcpat_5170000000000000000000000000000000000000000000000000000000000004"
	)
	clientID := models.SignInClientID(models.AgentTypeClaudeCode)
	baseURL, _ := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, llm *mgwdb.LLM, app *mgwdb.App) {
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		member := &mgwdb.App{Name: "Member App", IsActive: true, UserID: signInUserID, ProjectID: project, ProjectCode: "P9", ManagedByProject: true}
		require.NoError(t, d.Create(member).Error)
		require.NoError(t, d.Create(&mgwdb.AppLLM{AppID: member.ID, LLMID: llm.ID, IsActive: true}).Error)
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "Claude Code", UserID: signInUserID, Scope: "llm"}).Error)
		token := func(raw string, appID, projectID uint) {
			require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(raw), TokenEncrypted: "x", ClientID: clientID,
				UserID: signInUserID, AppID: appID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour),
				SignIn: mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode, ProjectID: projectID}}).Error)
		}
		token(onMemberApp, member.ID, project)
		token(onStandaloneApp, app.ID, project)
		token(noProjectMember, member.ID, 0)
		// An agent's member App in the same project, as the hub ships it:
		// its project owns it, so it has no owner user here.
		agent := &mgwdb.App{Name: "Agent member App", IsActive: true, ProjectID: project, ProjectCode: "P9", ManagedByProject: true}
		require.NoError(t, d.Create(agent).Error)
		require.NoError(t, d.Create(&mgwdb.AppLLM{AppID: agent.ID, LLMID: llm.ID, IsActive: true}).Error)
		token(onAgentApp, agent.ID, project)
	})
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`
	llm := baseURL + "/llm/call/mock-openai/v1/chat/completions"

	status, body := gatewayPost(t, llm, onMemberApp, chat)
	assert.Equal(t, http.StatusOK, status, "its project's member App: %s", body)
	status, body = gatewayPost(t, llm, onStandaloneApp, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "a project-bound token on a standalone App: %s", body)
	status, body = gatewayPost(t, llm, noProjectMember, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "a token bound to no project on a member App: %s", body)
	status, body = gatewayPost(t, llm, onAgentApp, chat)
	assert.Equal(t, http.StatusUnauthorized, status, "a project-bound token on an agent's member App there: %s", body)
}

// TAS-84 znqr.34: Claude Code signed in at /x/claude-code sends its model
// calls there; the Microgateway routes them to the App's LLM, by the model.
func TestEdge_ClaudeCodeSignInPath(t *testing.T) {
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "mock-upstream-key" || r.Header.Get("Authorization") != "" {
			http.Error(w, "unexpected upstream request "+r.URL.Path, http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"pong"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":6,"output_tokens":5}}`))
	}))
	t.Cleanup(vendor.Close)

	signInToken := fmt.Sprintf("mcpat_%064x", time.Now().UnixNano())
	var db *gorm.DB
	var appID uint
	clientID := models.SignInClientID(models.AgentTypeClaudeCode)
	baseURL, _ := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, llm *mgwdb.LLM, app *mgwdb.App) {
		db, appID = d, app.ID
		require.NoError(t, d.Model(llm).Updates(map[string]any{"vendor": "anthropic", "endpoint": vendor.URL, "default_model": "claude-opus-5-5",
			"allowed_models": []byte(`["claude-opus-.*"]`)}).Error)
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "Claude Code", UserID: signInUserID, Scope: "llm"}).Error)
		require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(signInToken), TokenEncrypted: "x", ClientID: clientID,
			UserID: signInUserID, AppID: app.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour),
			SignIn: mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode}}).Error)
	})
	const body = `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"ping"}]}`
	gw := baseURL + "/x/claude-code"

	status, got := gatewayPost(t, gw+"/v1/messages?beta=true", signInToken, body)
	require.Equal(t, http.StatusOK, status, "%s", got)
	assert.Contains(t, string(got), "pong")
	var events []mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		events = nil
		return db.Where("app_id = ?", appID).Find(&events).Error == nil && len(events) > 0
	}, 10*time.Second, 50*time.Millisecond, "the edge recorded no analytics")
	require.NotNil(t, events[0].IdentityUserID)
	assert.EqualValues(t, signInUserID, *events[0].IdentityUserID)
	assert.Equal(t, models.AgentTypeClaudeCode, events[0].AgentTypeID)

	status, got = gatewayGet(t, gw+"/v1/models?limit=1000", signInToken)
	require.Equal(t, http.StatusOK, status, "%s", got)
	assert.Contains(t, string(got), `"id":"claude-opus-5-5"`)
	assert.NotContains(t, string(got), "gpt-secret")

	// GitHub Copilot CLI sends the token as an Anthropic API key, to the
	// LLM's own endpoint.
	req, err := http.NewRequest(http.MethodPost, baseURL+"/llm/rest/mock-openai/v1/messages", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Api-Key", signInToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", got)
	assert.Contains(t, string(got), "pong")

	status, got = gatewayPost(t, gw+"/v1/messages", signInToken, `{"model":"claude-haiku-4-5","messages":[]}`)
	assert.Equal(t, http.StatusForbidden, status, "a model no LLM of the App allows: %s", got)
	status, got = gatewayPost(t, gw+"/v1/messages", trafficTestToken, body)
	assert.Equal(t, http.StatusUnauthorized, status, "an App key: %s", got)
	status, got = gatewayPost(t, baseURL+"/x/codex/v1/messages", signInToken, body)
	assert.Equal(t, http.StatusUnauthorized, status, "another agent type's path: %s", got)
	status, got = gatewayGet(t, gw+"/managed/settings", signInToken)
	assert.Equal(t, http.StatusMisdirectedRequest, status, "Studio's path: %s", got)
}

// Routing at the sign-in path costs no database read: a request there reads
// what the same request to the LLM's own endpoint reads, the token and the
// App once each.
func TestEdge_SignInPathReadsOnce(t *testing.T) {
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn","usage":{"input_tokens":6,"output_tokens":5}}`))
	}))
	t.Cleanup(vendor.Close)
	signInToken := fmt.Sprintf("mcpat_%064x", time.Now().UnixNano())
	var mu sync.Mutex
	reads := map[string]int{}
	clientID := models.SignInClientID(models.AgentTypeClaudeCode)
	baseURL, _ := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, llm *mgwdb.LLM, app *mgwdb.App) {
		require.NoError(t, d.Model(llm).Updates(map[string]any{"vendor": "anthropic", "endpoint": vendor.URL, "default_model": "claude-opus-5-5"}).Error)
		require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
		require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "Claude Code", UserID: signInUserID, Scope: "llm"}).Error)
		require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(signInToken), TokenEncrypted: "x", ClientID: clientID,
			UserID: signInUserID, AppID: app.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour),
			SignIn: mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode}}).Error)
		count := func(tx *gorm.DB) {
			mu.Lock()
			defer mu.Unlock()
			reads[tx.Statement.Table]++
		}
		require.NoError(t, d.Callback().Query().After("gorm:query").Register("test:count", count))
		require.NoError(t, d.Callback().Row().After("gorm:row").Register("test:count", count))
	})
	const body = `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"ping"}]}`
	readsOf := func(do func() (int, []byte)) map[string]int {
		t.Helper()
		// The analytics of a request may still be read during the next one,
		// which only adds reads: the fewest of a few runs are its own.
		var got map[string]int
		for i := range 5 {
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			reads = map[string]int{}
			mu.Unlock()
			status, answer := do()
			require.Equal(t, http.StatusOK, status, "%s", answer)
			mu.Lock()
			this := maps.Clone(reads)
			mu.Unlock()
			switch {
			case i == 0: // fills the caches
			case got == nil:
				got = this
			default:
				maps.DeleteFunc(got, func(table string, _ int) bool { return this[table] == 0 })
				for table := range got {
					got[table] = min(got[table], this[table])
				}
			}
		}
		return got
	}
	direct := readsOf(func() (int, []byte) {
		return gatewayPost(t, baseURL+"/llm/call/mock-openai/v1/messages", signInToken, body)
	})
	messages := readsOf(func() (int, []byte) { return gatewayPost(t, baseURL+"/x/claude-code/v1/messages", signInToken, body) })
	list := readsOf(func() (int, []byte) { return gatewayGet(t, baseURL+"/x/claude-code/v1/models", signInToken) })
	t.Logf("reads by table: /llm/call/ %v, messages %v, models %v", direct, messages, list)
	for name, got := range map[string]map[string]int{"/llm/call/": direct, "messages": messages, "models": list} {
		assert.Equal(t, 1, got["access_tokens"], "%s reads the token once", name)
		assert.Equal(t, 1, got["apps"], "%s reads the App once", name)
	}
	assert.Equal(t, direct, messages)
	for table, n := range list {
		assert.LessOrEqual(t, n, direct[table], "models: %s", table)
	}
}
