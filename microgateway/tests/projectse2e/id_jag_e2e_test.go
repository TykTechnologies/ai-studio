package projectse2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// TAS-84 znqr.39 (R5) end to end: Studio issues Alice an access token for
// the Agent App an OAuth client is bound to, from a validated ID-JAG
// (services.IssueIDJAGToken, as the token endpoint does after the
// Enterprise validator), and an edge serves it on the Agent's MCP tool,
// though Alice does not own the Agent: whether the token reached the edge
// in its snapshot or is looked up on the hub after it. Once the client is
// unbound the edge refuses both.
func TestE2E_IDJAGTokenOnTheEdge(t *testing.T) {
	s := startStudio(t, studioDB(t))
	up := newUpstream(t)

	owner := &models.User{Email: "agent-owner@example.test", Name: "Ada", EmailVerified: true}
	alice := &models.User{Email: "alice@example.test", Name: "Alice", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)
	require.NoError(t, s.db.Create(alice).Error)
	issuer := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.test", Audience: "api://studio", Enabled: true, AcceptIDJAG: true}
	require.NoError(t, s.db.Create(issuer).Error)
	_, err := s.svc.LinkUserExternalIdentity(alice.ID, issuer.ID, "alice-sub")
	require.NoError(t, err)

	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Weather","version":"1.0.0"},"servers":[{"url":%q}],"paths":{"/forecast":{"get":{"operationId":"getForecast","responses":{"200":{"description":"ok"}}}}}}`, up.URL)
	tool, err := s.svc.CreateTool("Weather", "", models.ToolTypeREST, base64.StdEncoding.EncodeToString([]byte(spec)), 5, "", "")
	require.NoError(t, err)
	tool.AddOperation("getForecast")
	tool.MCPAccessDisabled = false
	require.NoError(t, s.db.Save(tool).Error)
	tool, err = s.svc.GetToolByID(tool.ID)
	require.NoError(t, err)

	// The Agent acts for Alice, so her entitlements narrow it (TAS-84
	// znqr.25): with group filtering (ENT) she needs a group holding the tool.
	tools := &models.ToolCatalogue{Name: "Alice's tools", Tools: []models.Tool{*tool}}
	require.NoError(t, s.db.Create(tools).Error)
	require.NoError(t, s.db.Create(&models.Group{Name: "Alice's group", Users: []models.User{*alice}, ToolCatalogues: []models.ToolCatalogue{*tools}}).Error)

	agent, err := s.svc.CreateApp("Support bot", "", owner.ID, nil, nil, []uint{tool.ID}, nil, nil, nil, coresvc.WithAgent(coresvc.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(s.svc, agent.ID))
	agent, err = s.svc.GetAppByID(agent.ID)
	require.NoError(t, err)

	client := &models.OAuthClient{ClientID: "agent-client", ClientSecret: "hashed", ClientName: "Agent client",
		TokenEndpointAuthMethod: "client_secret_basic", GrantTypes: ta.JWTBearerGrantType, Scope: "mcp"}
	require.NoError(t, s.db.Create(client).Error)
	binding := &models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingOAuthClient, ClientID: client.ClientID, ApprovalStatus: models.TokenBindingApproved}
	require.NoError(t, s.db.Create(binding).Error)

	tokens := coresvc.NewOAuthTokenService(s.db, time.Hour, 24*time.Hour)
	issue := func() string {
		t.Helper()
		issued, refusal, err := s.svc.IssueIDJAGToken(context.Background(), tokens, coresvc.IDJAGTokenRequest{
			Client: client, Agent: agent, Scope: "mcp",
			Assertion: &ta.IDJAGResult{
				Result: ta.Result{IssuerID: issuer.ID, IssuerSlug: issuer.Slug, ClientID: client.ClientID, Subject: "alice-sub",
					Identity: &authidentity.IdentityContext{
						CredentialType: authidentity.CredentialJWT,
						Subject:        &authidentity.Principal{Issuer: issuer.IssuerURL, ID: "alice-sub", Verification: authidentity.VerificationVerified},
						Actor:          &authidentity.Principal{Issuer: issuer.IssuerURL, ID: "bot", Verification: authidentity.VerificationVerified},
						Client:         &authidentity.Client{ID: client.ClientID},
					}},
				Scope: "mcp", ExpiresAt: time.Now().Add(10 * time.Minute), Claims: map[string]any{"sub": "alice-sub"},
			},
		})
		require.NoError(t, err)
		require.Nil(t, refusal)
		return issued.AccessToken
	}
	inSnapshot := issue()

	e := startHubEdge(t, "edge-idjag", s.addr)
	s.push(t, e.id)
	path := "/tools/" + tool.Slug + "/mcp"
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"idjag-e2e","version":"1"}}}`
	served := func(token string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, e.baseURL+path, strings.NewReader(initialize))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	var code int
	var body string
	require.Eventually(t, func() bool { code, body = served(inSnapshot); return code == http.StatusOK },
		10*time.Second, 100*time.Millisecond, "the snapshot's ID-JAG token is served: %d %s", code, body)
	code, body = served(issue())
	require.Equal(t, http.StatusOK, code, "a token issued after the snapshot is looked up on the hub: %s", body)

	// The Agent's own key switched off, its App on, without a configuration
	// push. The edge misses that Studio revoked the Agent's tokens, and
	// refuses the Agent all the same: a held token, and a new one.
	s.loseRevocations.Store(true)
	require.NoError(t, s.svc.DeactivateAppCredential(agent.ID))
	for name, token := range map[string]string{"held": inSnapshot, "new": issue()} {
		require.Eventually(t, func() bool { code, body = served(token); return code == http.StatusForbidden },
			10*time.Second, 100*time.Millisecond, "a %s token is refused while the key is off", name)
		assert.Contains(t, body, authidentity.ErrAgentSuspended, name)
	}
	require.Positive(t, s.lostRevocations.Load())
	s.loseRevocations.Store(false)

	// With the event (oauth.tokens.revoked), the edge drops the tokens it
	// holds: they are invalid (401), and stay so once the key is on again.
	reactivated := func() string {
		t.Helper()
		require.NoError(t, agentkey.Approve(s.svc, agent.ID))
		token := issue()
		require.Eventually(t, func() bool { code, _ = served(token); return code == http.StatusOK },
			10*time.Second, 100*time.Millisecond, "a new token is served once the key is on again")
		return token
	}
	revoked := reactivated()
	require.NoError(t, s.svc.DeactivateAppCredential(agent.ID))
	require.Eventually(t, func() bool { code, _ = served(revoked); return code == http.StatusUnauthorized },
		10*time.Second, 100*time.Millisecond, "a revoked token is invalid")
	held := reactivated()
	code, _ = served(revoked)
	assert.Equal(t, http.StatusUnauthorized, code, "the revoked one is not")

	// Unbind the client: the Agent no longer accepts its ID-JAG tokens.
	require.NoError(t, s.db.Delete(binding).Error)
	s.push(t, e.id)
	require.Eventually(t, func() bool { code, _ = served(held); return code == http.StatusUnauthorized },
		10*time.Second, 100*time.Millisecond, "an unbound client's token is refused")
	code, body = served(issue())
	assert.Equal(t, http.StatusUnauthorized, code, "the hub refuses a new token of an unbound client: %s", body)
}
