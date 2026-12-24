package proxy

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
)

// The agent checks apply to every credential, however it is sent, on every
// route: a suspended agent and one below its minimum assurance are refused,
// and an ordinary App is served, with its identity. On a Microgateway, whose
// agents come from its registry (ResolveAgent), and on Studio's own gateway,
// whose Apps carry the agent's status.
func TestAgentChecks_EveryCredentialAndRoute(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	llm := &models.LLM{Name: "Claude", Vendor: models.ANTHROPIC, Active: true, APIEndpoint: "http://127.0.0.1:1", DefaultModel: "m"}
	require.NoError(t, db.Create(llm).Error)
	ds := &models.Datasource{Name: "Docs", Active: true}
	require.NoError(t, db.Create(ds).Error)
	require.NoError(t, db.Model(f.appA).Association("LLMs").Append(llm))
	require.NoError(t, db.Model(f.appA).Association("Datasources").Append(ds))
	require.NoError(t, f.proxy.loadResources())
	s := newProjectSetup(t, db, f.service, f.userA.ID)
	s.member(f.appA, "APL-A")
	s.f.def = "APL-A"

	tool := f.toolA.Slug
	tools := []string{"/tools/" + tool, "/tools/" + tool + "/mcp", "/tools/" + tool + "/mcp/message"}
	others := []string{"/llm/rest/claude/v1/messages", "/llm/call/claude/v1/messages", "/datasource/docs", "/ai/claude/v1/chat/completions", "/anthropic/claude/v1/messages"}
	every := append(append([]string{}, tools...), others...)
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	key := f.appA.Credential.Secret
	oauth := f.mintOAuthToken(t, "oauth-token", f.userA.ID, &f.appA.ID, oauthscope.MCP)

	plugins, tokens := newFakeAuthPlugins(), newFakeTokenAuth()
	for kind, slug := range map[string]string{AuthTargetTool: tool, AuthTargetLLM: "claude", AuthTargetDatasource: "docs"} {
		plugins.attach(kind, slug)
		tokens.enable(kind, slug)
	}
	plugins.accept["plugin-credential"] = f.appA.ID
	tokens.accept("jwt", f.appA.ID)

	ways := []struct {
		name  string
		send  func(*http.Request)
		paths []string
		hooks AuthHooks
	}{
		{"App key, Bearer", header("Authorization", "Bearer "+key), every, AuthHooks{}},
		{"App key, Authorization", header("Authorization", key), append([]string{"/datasource/docs", "/ai/claude/v1/chat/completions"}, tools...), AuthHooks{}},
		{"App key, x-api-key", header("X-Api-Key", key), []string{"/llm/rest/claude/v1/messages", "/anthropic/claude/v1/messages"}, AuthHooks{}},
		{"App key, query", func(r *http.Request) { r.URL.RawQuery = "apiKey=" + key }, tools, AuthHooks{}},
		{"personal key, Bearer", header("Authorization", "Bearer "+s.key), every, AuthHooks{}},
		{"personal key, Authorization", header("Authorization", s.key), append([]string{"/datasource/docs"}, tools...), AuthHooks{}},
		{"OAuth token", header("Authorization", "Bearer "+oauth), tools[1:], AuthHooks{}},
		{"auth plugin, Bearer", header("Authorization", "Bearer plugin-credential"), every, AuthHooks{CustomAuth: plugins.hook}},
		{"auth plugin, Authorization", header("Authorization", "plugin-credential"), tools, AuthHooks{CustomAuth: plugins.hook}},
		{"native token", header("Authorization", "Bearer jwt"), every, AuthHooks{TokenAuth: tokens.hook}},
	}
	states := []struct {
		name, code string
		status     string
		min        authidentity.Assurance
	}{
		{"an ordinary App", "", "", ""},
		{"a suspended agent", authidentity.ErrAgentSuspended, models.AgentStatusSuspended, ""},
		{"an agent below its minimum assurance", authidentity.ErrInsufficientIdentityAssurance, models.AgentStatusActive, authidentity.AssuranceAttested},
	}
	t.Cleanup(func() { f.proxy.credValidator.SetAuthHooks(nil) })

	for _, edge := range []bool{true, false} {
		gateway := map[bool]string{true: "Microgateway", false: "Studio"}[edge]
		for _, state := range states {
			if !edge && state.min != "" {
				continue // enforced from the Microgateway's registry only
			}
			if !edge {
				kind := models.AppKindApp
				if state.status != "" {
					kind = models.AppKindAgent
				}
				require.NoError(t, db.Exec("UPDATE apps SET kind = ?, agent_status = ? WHERE id = ?", kind, state.status, f.appA.ID).Error)
			}
			for _, way := range ways {
				if !edge && way.hooks.TokenAuth != nil {
					continue // Studio's own gateway has no native token auth
				}
				hooks := way.hooks
				if edge {
					hooks.ResolveAgent = func(_ *http.Request, id *AuthIdentity) error {
						switch state.status {
						case "":
							return nil
						case models.AgentStatusSuspended:
							return authidentity.NewError(authidentity.ErrAgentSuspended, "suspended")
						}
						id.AgentID, id.AgentMinAssurance = strconv.FormatUint(uint64(f.appA.ID), 10), state.min
						return nil
					}
				}
				f.proxy.credValidator.SetAuthHooks(&hooks)
				for _, path := range way.paths {
					t.Run(gateway+"/"+state.name+"/"+way.name+path, func(t *testing.T) {
						r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
						way.send(r)
						served, w := false, httptest.NewRecorder()
						var id *AuthIdentity
						f.proxy.credValidator.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
							served, id = true, AuthIdentityFromContext(r.Context())
						})).ServeHTTP(w, r)
						if state.code != "" {
							assert.False(t, served)
							assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
							assert.Contains(t, w.Body.String(), state.code)
							return
						}
						require.True(t, served, "%d %s", w.Code, w.Body.String())
						require.NotNil(t, id)
						assert.Equal(t, f.appA.ID, id.AppID)
					})
				}
			}
		}
	}
}
