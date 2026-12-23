package proxy

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// A coding agent's sign-in token (znqr.32, scope llm) is refused by the
// embedded gateway everywhere: on LLM routes, where it takes no OAuth token
// (the Microgateway serves sign-in tokens, znqr.33), and on its App's MCP
// tools, which need the mcp scope.
func TestSignInToken_RefusedByTheEmbeddedGateway(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	require.NoError(t, models.EnsureSignInClients(db))

	row, code, err := services.NewAuthCodeService(db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: models.SignInClientID(models.AgentTypeClaudeCode), UserID: f.userA.ID, RedirectURI: "http://127.0.0.1/callback",
		Scope: oauthscope.LLM, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &f.appA.ID,
	})
	require.NoError(t, err)
	issued, err := services.NewOAuthTokenService(db, time.Hour, time.Hour).RedeemAuthCode(code, row)
	require.NoError(t, err)
	var at models.AccessToken
	require.NoError(t, db.Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).First(&at).Error)
	require.Equal(t, models.AgentTypeClaudeCode, at.AgentType, "a sign-in token")

	serve := func(req *http.Request) int {
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, req)
		return rr.Code
	}
	for _, path := range []string{
		"/llm/call/some-llm/v1/chat/completions",
		"/llm/rest/some-llm/v1/chat/completions",
		"/llm/stream/some-llm/v1/chat/completions",
		"/ai/some-route/v1/chat/completions",
	} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{"model":"gpt-4"}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+issued.AccessToken)
		assert.Equal(t, http.StatusUnauthorized, serve(req), path)
	}
	assert.Equal(t, http.StatusUnauthorized, serve(mcpListRequest(t, f.toolA.Slug, issued.AccessToken)), "llm does not grant mcp")
}

// The binding of a sign-in token fills the verified agent_type and
// managed_policy; a differing declared header is a conflict.
func TestIdentitySources_SignInBinding(t *testing.T) {
	run := func(b models.SignInBinding, headers ...string) *AuthIdentity {
		id := &AuthIdentity{}
		ctx := withSignInBinding(WithAuthIdentity(context.Background(), id), b)
		r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(ctx)
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		applyIdentitySources(r, nil)
		return id
	}

	id := run(models.SignInBinding{AgentType: "claude_code", PolicyID: "acme", PolicyVersion: "3"},
		authidentity.HeaderAgentType, "codex", authidentity.HeaderPolicy, "acme@2")
	require.NotNil(t, id.AgentType)
	assert.Equal(t, "claude_code", id.AgentType.ID)
	assert.Equal(t, authidentity.AgentTypeToken, id.AgentType.Source)
	require.NotNil(t, id.ManagedPolicy)
	assert.Equal(t, authidentity.VerificationVerified, id.ManagedPolicy.Verification)
	assert.Equal(t, "3", id.ManagedPolicy.Version)
	assert.True(t, id.AgentTypeConflict)
	assert.True(t, id.ManagedPolicyConflict)

	// An agent type without a policy: the policy header stays declared.
	id = run(models.SignInBinding{AgentType: "codex"}, authidentity.HeaderPolicy, "acme@2")
	assert.Equal(t, authidentity.AgentTypeToken, id.AgentType.Source)
	require.NotNil(t, id.ManagedPolicy)
	assert.Equal(t, authidentity.VerificationDeclared, id.ManagedPolicy.Verification)

	// No binding: declared only.
	id = run(models.SignInBinding{}, authidentity.HeaderAgentType, "codex")
	assert.Equal(t, authidentity.AgentTypeDeclared, id.AgentType.Source)
}
