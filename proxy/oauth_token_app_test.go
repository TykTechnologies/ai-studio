package proxy

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
)

// TAS-84 znqr.39: which App an OAuth access token may be used as. A
// consented token: an App its user owns. An ID-JAG token: the Agent App its
// client is bound to (AuthHooks.OAuthClientAgent), which only the
// Microgateway knows; elsewhere it is refused. An unknown grant: refused.
func TestOAuthTokenAppRefusal(t *testing.T) {
	agent := &models.App{ID: 7, UserID: 1, Kind: models.AppKindAgent}
	consented := &models.AccessToken{UserID: 1, ClientID: "c"}
	alicesConsent := &models.AccessToken{UserID: 2, ClientID: "c"}
	idjag := &models.AccessToken{UserID: 2, ClientID: "bound", Grant: models.AccessTokenGrantIDJAG}
	bound := func(clientID string) (uint, bool) {
		if clientID == "bound" {
			return 7, true
		}
		if clientID == "elsewhere" {
			return 8, true
		}
		return 0, false
	}

	studio := &CredentialValidator{}
	assert.Empty(t, studio.oauthTokenAppRefusal(consented, agent))
	assert.NotEmpty(t, studio.oauthTokenAppRefusal(alicesConsent, agent), "not her App")
	assert.Contains(t, studio.oauthTokenAppRefusal(idjag, agent), "Microgateways only", "no hook: refused")
	studio.SetAuthHooks(&AuthHooks{})
	assert.Contains(t, studio.oauthTokenAppRefusal(idjag, agent), "Microgateways only", "nil hook: refused")

	edge := &CredentialValidator{}
	edge.SetAuthHooks(&AuthHooks{OAuthClientAgent: bound})
	assert.Empty(t, edge.oauthTokenAppRefusal(idjag, agent), "the bound Agent, though Alice does not own it")
	assert.NotEmpty(t, edge.oauthTokenAppRefusal(&models.AccessToken{UserID: 2, ClientID: "elsewhere", Grant: models.AccessTokenGrantIDJAG}, agent), "bound to another App")
	assert.NotEmpty(t, edge.oauthTokenAppRefusal(&models.AccessToken{UserID: 2, ClientID: "unbound", Grant: models.AccessTokenGrantIDJAG}, agent), "unbound")
	assert.NotEmpty(t, edge.oauthTokenAppRefusal(&models.AccessToken{UserID: 1, ClientID: "bound", Grant: "future_grant"}, agent), "unknown grant, even for the owner")
	assert.NotEmpty(t, edge.oauthTokenAppRefusal(alicesConsent, agent))

	// An agent its project owns is not its creator's: their consented
	// token is refused for it.
	pid := uint(3)
	projectAgent := &models.App{ID: 9, UserID: 1, Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject, ProjectID: &pid}
	assert.NotEmpty(t, studio.oauthTokenAppRefusal(consented, projectAgent), "the project's App, not its creator's")
}

// zcgh: a sign-in token is refused on an agent's App. A Microgateway's
// App carries no kind, so AuthHooks.AgentApp (its agent registry) says
// which Apps are agents'; where the App's kind says so, SignInAppRefusal
// answers alone.
func TestOAuthTokenAppRefusal_SignInOnAgentApp(t *testing.T) {
	edgeApp := &models.App{ID: 7, UserID: 1} // no kind, as on an edge
	signIn := &models.AccessToken{UserID: 1, ClientID: "c", SignInBinding: models.SignInBinding{AgentType: models.AgentTypeClaudeCode}}
	consented := &models.AccessToken{UserID: 1, ClientID: "c"}

	edge := &CredentialValidator{}
	edge.SetAuthHooks(&AuthHooks{AgentApp: func(appID uint) bool { return appID == 7 }})
	assert.Equal(t, models.SignInAgentAppRefusal, edge.oauthTokenAppRefusal(signIn, edgeApp), "an agent's App by the registry")
	assert.Empty(t, edge.oauthTokenAppRefusal(signIn, &models.App{ID: 5, UserID: 1}), "an App the registry does not hold")
	assert.Empty(t, edge.oauthTokenAppRefusal(consented, edgeApp), "not a sign-in token: an MCP token for an agent App the user owns")

	studio := &CredentialValidator{}
	assert.Empty(t, studio.oauthTokenAppRefusal(signIn, edgeApp), "no hook, no kind: nothing says agent")
	assert.Equal(t, models.SignInAgentAppRefusal, studio.oauthTokenAppRefusal(signIn, &models.App{ID: 7, UserID: 1, Kind: models.AppKindAgent}), "the App's own kind")
}

// TAS-84 znqr.39, through the credential validator: user A's ID-JAG token
// for user B's App, made an Agent and bound to the token's client, reaches
// that App's tool where the gateway knows the binding, and the request's
// identity records A as the verified subject, the ID-JAG's actor, and the
// Agent. Without the hook (Studio's embedded gateway) the token is refused,
// and so is a consented token of A's for B's App.
func TestOAuthIDJAGTokenThroughTheValidator(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	// Raw: the App hooks keep kind and agent_status to their own writers.
	require.NoError(t, db.Exec("UPDATE apps SET kind = ?, agent_status = ? WHERE id = ?", models.AppKindAgent, models.AgentStatusActive, f.appB.ID).Error)
	f.appB.Kind, f.appB.AgentStatus = models.AppKindAgent, models.AgentStatusActive
	require.NoError(t, f.proxy.loadResources())

	consented := f.mintOAuthToken(t, "token-a-consent-for-b", f.userA.ID, &f.appB.ID, oauthscope.MCP)
	idjag := f.mintOAuthToken(t, "token-a-idjag-for-b", f.userA.ID, &f.appB.ID, oauthscope.MCP)
	require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(idjag)).Updates(map[string]any{
		"grant_type": models.AccessTokenGrantIDJAG,
		"identity":   `{"subject":{"iss":"https://idp.example","id":"alice-sub","verification":"verified"},"actor":{"iss":"https://idp.example","id":"bot","verification":"verified"},"prior_actors":[]}`,
	}).Error)

	var seen *AuthIdentity
	spy := func() http.Handler {
		seen = nil
		return f.proxy.credValidator.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = AuthIdentityFromContext(r.Context())
		}))
	}
	serve := func(token string) int {
		rr := httptest.NewRecorder()
		spy().ServeHTTP(rr, mcpListRequest(t, f.toolB.Slug, token))
		return rr.Code
	}

	// Studio's embedded gateway: no OAuthClientAgent hook.
	assert.Equal(t, http.StatusUnauthorized, serve(idjag))
	assert.Nil(t, seen)

	agentID := strconv.FormatUint(uint64(f.appB.ID), 10)
	f.proxy.credValidator.SetAuthHooks(&AuthHooks{
		OAuthClientAgent: func(clientID string) (uint, bool) { return f.appB.ID, clientID == "acl-test-client" },
		ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
			if id.AppID == f.appB.ID {
				id.AgentID = agentID
			}
			return nil
		},
	})
	// The Agent acts for A, so A's entitlements narrow it (TAS-84 znqr.25):
	// with group filtering (ENT), A needs a group holding B's tool.
	if group_access.IsFilteringEnabled() {
		assert.Equal(t, http.StatusForbidden, serve(idjag), "A is in no group")
		assert.Nil(t, seen)
	}
	tools := &models.ToolCatalogue{Name: "A's tools", Tools: []models.Tool{*f.toolB}}
	require.NoError(t, db.Create(tools).Error)
	require.NoError(t, db.Create(&models.Group{Name: "A's group", Users: []models.User{*f.userA}, ToolCatalogues: []models.ToolCatalogue{*tools}}).Error)

	require.Equal(t, http.StatusOK, serve(idjag))
	require.NotNil(t, seen)
	assert.True(t, seen.Delegated, "an ID-JAG token acts for its subject")
	assert.Equal(t, f.userA.ID, seen.UserID, "the subject's Studio user")
	assert.Equal(t, f.appB.ID, seen.AppID)
	assert.Equal(t, agentID, seen.AgentID)
	require.NotNil(t, seen.Subject)
	assert.Equal(t, "alice-sub", seen.Subject.ID)
	assert.True(t, seen.Subject.Verified())
	require.NotNil(t, seen.Actor)
	assert.Equal(t, "bot", seen.Actor.ID)

	assert.Equal(t, http.StatusUnauthorized, serve(consented), "consent grants only an App its user owns")
}
