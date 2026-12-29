package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// The ids detection gives are the catalog's.
func TestDetectedAgentTypesAreInTheCatalog(t *testing.T) {
	assert.Equal(t, models.AgentTypeClaudeCode, agentident.ClaudeCode)
	assert.Equal(t, models.AgentTypeCodex, agentident.Codex)
	assert.Equal(t, models.AgentTypeOpenCode, agentident.OpenCode)
	assert.Equal(t, models.AgentTypeGoose, agentident.Goose)
	assert.Equal(t, models.AgentTypeCopilot, agentident.Copilot)
	assert.Equal(t, models.AgentTypeGeminiCLI, agentident.GeminiCLI)
}

// A coding agent that declares nothing is detected with agent tracing off,
// as a detected type: never verified, so never a policy input.
func TestIdentitySources_DetectedAgent(t *testing.T) {
	require.False(t, agenttrace.Enabled())
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("User-Agent", "claude-cli/2.1.355 (external, cli)")
	req.Header.Set("X-Claude-Code-Session-Id", "c8f8137c-8377-4e3d-81ad-c20c1b346bb2")
	req.Header.Set(authidentity.HeaderSessionID, "declared-session")
	var got *AuthIdentity
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = AuthIdentityFromContext(r.Context())
		w.WriteHeader(http.StatusTeapot)
	})
	rr := httptest.NewRecorder()
	h.proxy.credValidator.Middleware(next).ServeHTTP(rr, req)
	require.Equal(t, http.StatusTeapot, rr.Code, "body: %s", rr.Body.String())
	require.NotNil(t, got)
	assert.Equal(t, &authidentity.AgentType{ID: "claude_code", Version: "2.1.355", Source: authidentity.AgentTypeDetected}, got.AgentType)
	assert.False(t, got.AgentType.Verified())
	assert.False(t, got.AgentTypeConflict)
	assert.Equal(t, "c8f8137c-8377-4e3d-81ad-c20c1b346bb2", got.SessionID, "the native id is preferred")
}

// Token > declared > detected, whatever the request's own headers say.
func TestIdentitySources_DetectedPrecedence(t *testing.T) {
	const cc = "claude-cli/2.1.355 (external, cli)"
	for _, tc := range []struct {
		name, token, declared, ua string
		want                      *authidentity.AgentType
		conflict                  bool
	}{
		{"nothing", "", "", "OpenAI/Python 2.1.0", nil, false},
		{"detected", "", "", cc, &authidentity.AgentType{ID: "claude_code", Version: "2.1.355", Source: authidentity.AgentTypeDetected}, false},
		{"declared beats detected", "", "codex", cc, &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeDeclared}, false},
		{"an unknown declared id is kept as sent", "", "my_agent", cc, &authidentity.AgentType{ID: "my_agent", Source: authidentity.AgentTypeDeclared}, false},
		{"an unreadable declared id is ignored", "", "custom:x", cc, &authidentity.AgentType{ID: "claude_code", Version: "2.1.355", Source: authidentity.AgentTypeDetected}, false},
		{"token beats detected", "opencode", "", cc, &authidentity.AgentType{ID: "opencode", Source: authidentity.AgentTypeToken}, false},
		{"token beats declared", "opencode", "codex", cc, &authidentity.AgentType{ID: "opencode", Source: authidentity.AgentTypeToken}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := &AuthIdentity{}
			ctx := withSignInBinding(WithAuthIdentity(context.Background(), id), models.SignInBinding{AgentType: tc.token})
			r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(ctx)
			r.Header.Set("User-Agent", tc.ua)
			if tc.declared != "" {
				r.Header.Set(authidentity.HeaderAgentType, tc.declared)
			}
			applyIdentitySources(r, nil)
			applyIdentitySources(r, nil) // the sign-in branch applies them twice
			assert.Equal(t, tc.want, id.AgentType)
			assert.Equal(t, tc.conflict, id.AgentTypeConflict)
		})
	}
}

// The Agent registry's type replaces a detected one, and what the request
// declares then conflicts with it.
func TestIdentitySources_RegistryBeatsDetected(t *testing.T) {
	for declared, conflict := range map[string]bool{"": false, "codex": true} {
		id := &AuthIdentity{}
		r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
		r = r.WithContext(WithAuthIdentity(r.Context(), id))
		r.Header.Set("User-Agent", "claude-cli/2.1.355 (external, cli)")
		if declared != "" {
			r.Header.Set(authidentity.HeaderAgentType, declared)
		}
		applyIdentitySources(r, nil)
		// As agentregistry applies it.
		id.ApplySources(authidentity.Sources{Registry: &authidentity.AgentType{ID: "opencode"}, Header: r.Header})
		assert.Equal(t, &authidentity.AgentType{ID: "opencode", Source: authidentity.AgentTypeRegistry}, id.AgentType)
		assert.True(t, id.AgentType.Verified())
		assert.Equal(t, conflict, id.AgentTypeConflict, "declared %q", declared)
	}
}

func BenchmarkApplyIdentitySources(b *testing.B) {
	for _, c := range []struct{ name, ua string }{
		{"no-match", "OpenAI/Python 2.1.0"},
		{"claude-code", "claude-cli/2.1.355 (external, cli)"},
	} {
		b.Run(c.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
			r.Header.Set("User-Agent", c.ua)
			r.Header.Set("X-Claude-Code-Session-Id", "c8f8137c-8377-4e3d-81ad-c20c1b346bb2")
			id := &AuthIdentity{}
			r = r.WithContext(WithAuthIdentity(r.Context(), id))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				*id = AuthIdentity{}
				applyIdentitySources(r, nil)
			}
		})
	}
}
