package grpc

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// edgeHash is what an edge sends for token: its SHA-256 in hex.
func edgeHash(token string) string {
	return strings.TrimPrefix(models.HashOAuthSecret(token), models.OAuthSecretHashPrefix)
}

type accessTokenWorld struct {
	db     *gorm.DB
	user   models.User
	client *models.OAuthClient
	tokens *services.OAuthTokenService
}

// mint issues a token for app through the token endpoint's service.
func (w *accessTokenWorld) mint(t *testing.T, appID uint) (*services.IssuedTokens, string) {
	t.Helper()
	row, code, err := services.NewAuthCodeService(w.db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: w.client.ClientID, UserID: w.user.ID, RedirectURI: "https://client.example.com/cb",
		Scope: "mcp", ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &appID,
	})
	require.NoError(t, err)
	issued, err := w.tokens.RedeemAuthCode(code, row)
	require.NoError(t, err)
	rt, err := w.tokens.FindRefreshToken(issued.RefreshToken)
	require.NoError(t, err)
	return issued, rt.FamilyID
}

func (w *accessTokenWorld) app(t *testing.T, name, namespace string) *models.App {
	t.Helper()
	tool := &models.Tool{Name: name + " tool", ToolType: models.ToolTypeREST, Namespace: namespace}
	require.NoError(t, w.db.Create(tool).Error)
	app := &models.App{Name: name, UserID: w.user.ID, IsActive: true, Namespace: namespace, Tools: []models.Tool{*tool}}
	require.NoError(t, w.db.Create(app).Error)
	return app
}

// ValidateAccessToken answers an edge that does not hold a token: valid
// with the token, App and client for a live token of an App its namespace
// serves; not_found for anything that is not (unknown, expired, revoked,
// another namespace's); a refusal for the rest; an error for a database
// fault.
func TestControlServer_ValidateAccessToken(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	// Each edge calls with a credential for its own namespace.
	// Registered in order: team-a takes the one namespace slot, team-b none.
	edgeNS := map[string]string{"edge-a": "team-a", "edge-b": "team-b", "edge-d": "default"}
	for _, id := range []string{"edge-a", "edge-b", "edge-d"} {
		_, err := server.RegisterEdge(edgeCtx(edgeNS[id]), &pb.EdgeRegistrationRequest{EdgeId: id, EdgeNamespace: edgeNS[id], Version: "1.0.0"})
		require.NoError(t, err)
	}

	w := &accessTokenWorld{db: db, tokens: services.NewOAuthTokenService(db, time.Hour, time.Hour)}
	w.user = models.User{Email: "c3-edge@example.com", Name: "C3"}
	require.NoError(t, db.Create(&w.user).Error)
	client, _, err := services.NewOAuthClientService(db).CreateClient("C3 client", []string{"https://client.example.com/cb"}, &w.user.ID, "mcp")
	require.NoError(t, err)
	w.client = client

	teamApp := w.app(t, "Team A app", "team-a")
	globalApp := w.app(t, "Global app", "")

	validate := func(t *testing.T, hash, edgeID string) *pb.AccessTokenValidationResponse {
		t.Helper()
		resp, err := server.ValidateAccessToken(edgeCtx(edgeNS[edgeID]), &pb.AccessTokenValidationRequest{TokenHash: hash, EdgeId: edgeID})
		require.NoError(t, err)
		return resp
	}
	requireNotFound := func(t *testing.T, resp *pb.AccessTokenValidationResponse) {
		t.Helper()
		assert.False(t, resp.Valid)
		assert.True(t, resp.NotFound, resp.ErrorMessage)
		assert.False(t, resp.TokenRefused)
		assert.Nil(t, resp.Token)
		assert.Nil(t, resp.App)
	}
	requireRefused := func(t *testing.T, resp *pb.AccessTokenValidationResponse, msg string) {
		t.Helper()
		assert.False(t, resp.Valid)
		assert.False(t, resp.NotFound, "a refusal of an existing token is not not_found")
		assert.True(t, resp.TokenRefused)
		assert.Contains(t, resp.ErrorMessage, msg)
		assert.Nil(t, resp.Token)
	}

	t.Run("a live token of the edge's namespace", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		resp := validate(t, edgeHash(issued.AccessToken), "edge-a")
		require.True(t, resp.Valid, resp.ErrorMessage)
		assert.Equal(t, edgeHash(issued.AccessToken), resp.Token.TokenHash)
		assert.Empty(t, resp.Token.TokenEncrypted)
		assert.Equal(t, uint32(teamApp.ID), resp.Token.AppId)
		assert.Equal(t, uint32(w.user.ID), resp.Token.UserId)
		assert.Equal(t, "mcp", resp.Token.Scope)
		assert.Equal(t, uint32(teamApp.ID), resp.App.Id)
		assert.Len(t, resp.App.ToolIds, 1, "the App comes with its tool grants")
		assert.Equal(t, w.client.ClientID, resp.Client.ClientId)
		assert.Equal(t, w.client.ClientID, resp.Token.ClientId)
	})

	t.Run("a global App's token on any licensed edge", func(t *testing.T) {
		issued, _ := w.mint(t, globalApp.ID)
		assert.True(t, validate(t, edgeHash(issued.AccessToken), "edge-d").Valid)
		assert.True(t, validate(t, edgeHash(issued.AccessToken), "edge-a").Valid)
	})

	t.Run("another namespace's token is not_found", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		requireNotFound(t, validate(t, edgeHash(issued.AccessToken), "edge-d"))
	})

	// The namespace is the credential's, never the request's (vhgj.163):
	// a request naming another namespace, or another namespace's edge, is
	// refused, and a request naming none is answered for the credential's.
	t.Run("cross-namespace requests", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		hash := edgeHash(issued.AccessToken)
		call := func(ctx context.Context, edgeID, ns string) (*pb.AccessTokenValidationResponse, error) {
			return server.ValidateAccessToken(ctx, &pb.AccessTokenValidationRequest{TokenHash: hash, EdgeId: edgeID, EdgeNamespace: ns})
		}

		resp, err := call(edgeCtx("default"), "edge-d", "team-a")
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "a default credential naming team-a")
		assert.Nil(t, resp)

		resp, err = call(edgeCtx("default"), "edge-a", "")
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "a default credential acting for team-a's edge")
		assert.Nil(t, resp)

		resp, err = call(edgeCtx("default"), "", "")
		require.NoError(t, err)
		requireNotFound(t, resp)

		resp, err = call(context.Background(), "edge-a", "team-a")
		assert.Equal(t, codes.Unauthenticated, status.Code(err), "no edge identity")
		assert.Nil(t, resp)

		resp, err = call(edgeCtx("team-a"), "", "team-a")
		require.NoError(t, err)
		assert.True(t, resp.Valid, resp.ErrorMessage)
	})

	t.Run("malformed and unknown hashes", func(t *testing.T) {
		requireNotFound(t, validate(t, "not-hex", "edge-a"))
		requireNotFound(t, validate(t, strings.Repeat("ab", 16), "edge-a"))
		requireNotFound(t, validate(t, edgeHash("mcpat_unknown"), "edge-a"))
		issued, _ := w.mint(t, teamApp.ID)
		requireNotFound(t, validate(t, models.HashOAuthSecret(issued.AccessToken), "edge-a")) // prefixed form
		requireNotFound(t, validate(t, issued.AccessToken, "edge-a"))                         // the token itself
	})

	// TAS-89 QA D2: a key that is switched off or regenerated takes the
	// App's issued tokens with it, so an edge that asks gets not_found.
	t.Run("a token whose App credential was deactivated or regenerated", func(t *testing.T) {
		svc := services.NewService(db)
		for _, change := range []struct {
			name  string
			apply func(t *testing.T, app *models.App)
		}{
			{"deactivated", func(t *testing.T, app *models.App) { require.NoError(t, svc.DeactivateCredential(app.CredentialID)) }},
			{"regenerated", func(t *testing.T, app *models.App) {
				require.NoError(t, db.Model(app).UpdateColumn("managed_by_project", true).Error)
				_, err := svc.RotateMemberAppKey(context.Background(), app.ID)
				require.NoError(t, err)
			}},
		} {
			t.Run(change.name, func(t *testing.T) {
				cred, err := svc.CreateCredential()
				require.NoError(t, err)
				require.NoError(t, cred.Activate(db))
				app := w.app(t, "D2 "+change.name, "team-a")
				require.NoError(t, db.Model(app).Update("credential_id", cred.ID).Error)
				issued, _ := w.mint(t, app.ID)
				require.True(t, validate(t, edgeHash(issued.AccessToken), "edge-a").Valid)
				change.apply(t, app)
				requireNotFound(t, validate(t, edgeHash(issued.AccessToken), "edge-a"))
			})
		}
	})

	t.Run("expired", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).
			Update("expires_at", time.Now().Add(-time.Second)).Error)
		requireNotFound(t, validate(t, edgeHash(issued.AccessToken), "edge-a"))
	})

	t.Run("revoked family", func(t *testing.T) {
		issued, family := w.mint(t, teamApp.ID)
		_, err := w.tokens.RevokeFamily(family)
		require.NoError(t, err)
		requireNotFound(t, validate(t, edgeHash(issued.AccessToken), "edge-a"))
	})

	t.Run("unlicensed namespace", func(t *testing.T) {
		issued, _ := w.mint(t, globalApp.ID)
		resp := validate(t, edgeHash(issued.AccessToken), "edge-b")
		assert.False(t, resp.Valid)
		assert.Contains(t, resp.ErrorMessage, "not licensed")
		assert.False(t, resp.NotFound || resp.TokenRefused, "says nothing about the token: an edge keeps one it holds")
	})

	t.Run("inactive app", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", teamApp.ID).Update("is_active", false).Error)
		defer db.Model(&models.App{}).Where("id = ?", teamApp.ID).Update("is_active", true)
		requireRefused(t, validate(t, edgeHash(issued.AccessToken), "edge-a"), services.AppInactiveMessage)
	})

	t.Run("no app binding", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		hash := edgeHash(issued.AccessToken)
		require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).Update("app_id", nil).Error)
		requireRefused(t, validate(t, hash, "edge-a"), "no app binding")
	})

	t.Run("app gone", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(issued.AccessToken)).Update("app_id", 999999).Error)
		requireRefused(t, validate(t, edgeHash(issued.AccessToken), "edge-a"), "app no longer exists")
	})

	t.Run("disabled user", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", w.user.ID).Update("disabled", true).Error)
		defer db.Model(&models.User{}).Where("id = ?", w.user.ID).Update("disabled", false)
		requireRefused(t, validate(t, edgeHash(issued.AccessToken), "edge-a"), "user is not active")
	})

	t.Run("app given to another user", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", teamApp.ID).Update("user_id", w.user.ID+1000).Error)
		defer db.Model(&models.App{}).Where("id = ?", teamApp.ID).Update("user_id", w.user.ID)
		requireRefused(t, validate(t, edgeHash(issued.AccessToken), "edge-a"), "not owned")
	})

	t.Run("client deleted", func(t *testing.T) {
		issued, _ := w.mint(t, teamApp.ID)
		require.NoError(t, db.Unscoped().Where("client_id = ?", w.client.ClientID).Delete(&models.OAuthClient{}).Error)
		requireRefused(t, validate(t, edgeHash(issued.AccessToken), "edge-a"), "client no longer exists")
	})

	t.Run("a database fault is an error, not a refusal", func(t *testing.T) {
		require.NoError(t, db.Exec("DROP TABLE access_tokens").Error)
		resp, err := server.ValidateAccessToken(edgeCtx("team-a"), &pb.AccessTokenValidationRequest{TokenHash: edgeHash("mcpat_x"), EdgeId: "edge-a"})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Nil(t, resp)
	})
}

// TAS-84 znqr.39 (R5): an ID-JAG token is valid for the Agent App its
// client is bound to, though its user (the subject) does not own the App,
// and carries its grant and identity to the edge. It is refused once the
// binding goes or the Agent is suspended; a token of an unknown grant is
// refused.
func TestControlServer_ValidateAccessToken_IDJAG(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	_, err := server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "edge-d", EdgeNamespace: "default", Version: "1.0.0"})
	require.NoError(t, err)

	owner := models.User{Email: "agent-owner@example.com", Name: "Owner"}
	alice := models.User{Email: "alice-subject@example.com", Name: "Alice"}
	require.NoError(t, db.Create(&owner).Error)
	require.NoError(t, db.Create(&alice).Error)
	require.NoError(t, db.Create(&models.OAuthClient{ClientID: "agent-client", ClientSecret: "hashed", ClientName: "Agent client",
		TokenEndpointAuthMethod: "client_secret_basic"}).Error)
	agent := &models.App{Name: "Support bot", UserID: owner.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(agent).Error)
	binding := &models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingOAuthClient, ClientID: "agent-client", ApprovalStatus: models.TokenBindingApproved}
	require.NoError(t, db.Create(binding).Error)

	const identity = `{"subject":{"iss":"https://acme.okta.com","id":"alice-sub","verification":"verified"}}`
	mint := func(t *testing.T, raw, grant string) string {
		t.Helper()
		appID := agent.ID
		require.NoError(t, db.Create(&models.AccessToken{Token: models.HashOAuthSecret(raw), ClientID: "agent-client", UserID: alice.ID,
			Scope: "mcp", ExpiresAt: time.Now().Add(time.Hour), AppID: &appID, Grant: grant, Identity: identity}).Error)
		return edgeHash(raw)
	}
	validate := func(t *testing.T, hash string) *pb.AccessTokenValidationResponse {
		t.Helper()
		resp, err := server.ValidateAccessToken(edgeCtx("default"), &pb.AccessTokenValidationRequest{TokenHash: hash, EdgeId: "edge-d"})
		require.NoError(t, err)
		return resp
	}

	// Refused as token_refused, not as not_found: it can be accepted again.
	requireRefused := func(t *testing.T, resp *pb.AccessTokenValidationResponse, msg string) {
		t.Helper()
		assert.False(t, resp.Valid)
		assert.False(t, resp.NotFound)
		assert.True(t, resp.TokenRefused)
		assert.Contains(t, resp.ErrorMessage, msg)
	}

	idjag := mint(t, "id-jag-token", models.AccessTokenGrantIDJAG)
	resp := validate(t, idjag)
	require.True(t, resp.Valid, resp.ErrorMessage)
	assert.Equal(t, uint32(alice.ID), resp.Token.UserId)
	assert.Equal(t, uint32(agent.ID), resp.Token.AppId)
	assert.Equal(t, models.AccessTokenGrantIDJAG, resp.Token.Grant)
	assert.JSONEq(t, identity, resp.Token.Identity)

	// The same App with a consented token of Alice's: she does not own it.
	consented := mint(t, "consented-token", "")
	resp = validate(t, consented)
	requireRefused(t, resp, "not owned by its user")

	unknown := mint(t, "unknown-grant-token", "future_grant")
	resp = validate(t, unknown)
	requireRefused(t, resp, "grant is not supported")

	require.NoError(t, db.Model(agent).Update("agent_status", models.AgentStatusSuspended).Error)
	resp = validate(t, idjag)
	requireRefused(t, resp, "suspended or revoked")
	require.NoError(t, db.Model(agent).Update("agent_status", models.AgentStatusActive).Error)
	require.True(t, validate(t, idjag).Valid)

	// The client rebound to another Agent: the token, minted for the
	// first, is refused (it never follows the client to the new App).
	other := &models.App{Name: "Other bot", UserID: owner.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(other).Error)
	require.NoError(t, db.Model(binding).Update("app_id", other.ID).Error)
	resp = validate(t, idjag)
	requireRefused(t, resp, "no longer bound")
	require.NoError(t, db.Model(binding).Update("app_id", agent.ID).Error)
	require.True(t, validate(t, idjag).Valid)

	require.NoError(t, db.Delete(binding).Error)
	resp = validate(t, idjag)
	requireRefused(t, resp, "no longer bound")
}

// TAS-154: a token issued for a Workload Authorization Grant is valid while
// the binding it was issued through is approved and leads to its App, a
// usable agent, and the binding's issuer is enabled and accepts WAGs.
func TestControlServer_ValidateAccessToken_WAG(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	_, err := server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "edge-d", EdgeNamespace: "default", Version: "1.0.0"})
	require.NoError(t, err)

	owner := models.User{Email: "wag-owner@example.com", Name: "System user"}
	require.NoError(t, db.Create(&owner).Error)
	issuer := models.TokenIssuer{Name: "Agents", Slug: "agents", IssuerURL: "https://idp.example", Audience: "https://gateway.example",
		TenantClaim: "iss", ClientIDClaim: "sub", Enabled: true, AcceptWAG: true}
	require.NoError(t, db.Create(&issuer).Error)
	clientID := services.WAGClientID(issuer.ID)
	require.NoError(t, db.Create(&models.OAuthClient{ClientID: clientID, ClientSecret: "hashed", ClientName: "WAG issuer"}).Error)
	agent := &models.App{Name: "WAG agent", UserID: owner.ID, IsActive: true, Kind: models.AppKindAgent}
	other := &models.App{Name: "Other agent", UserID: owner.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(agent).Error)
	require.NoError(t, db.Create(other).Error)
	binding := &models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenClient, IssuerID: issuer.ID, TenantID: "https://idp.example",
		ClientID: "agent-1", ApprovalStatus: models.TokenBindingApproved, Origin: models.TokenBindingOriginWAG}
	require.NoError(t, db.Create(binding).Error)

	identity := fmt.Sprintf(`{"actor":{"iss":"https://idp.example","id":"agent-1","verification":"verified"},"binding":{"issuer_id":%d,"tenant_id":"https://idp.example","client_id":"agent-1"}}`, issuer.ID)
	appID := agent.ID
	token := &models.AccessToken{Token: models.HashOAuthSecret("wag-token"), ClientID: clientID, UserID: owner.ID, Scope: "llm",
		ExpiresAt: time.Now().Add(time.Hour), AppID: &appID, Grant: models.AccessTokenGrantWAG, Identity: identity}
	require.NoError(t, db.Create(token).Error)

	validate := func(t *testing.T) *pb.AccessTokenValidationResponse {
		t.Helper()
		resp, err := server.ValidateAccessToken(edgeCtx("default"), &pb.AccessTokenValidationRequest{TokenHash: edgeHash("wag-token"), EdgeId: "edge-d"})
		require.NoError(t, err)
		return resp
	}
	resp := validate(t)
	require.True(t, resp.Valid, resp.ErrorMessage)
	assert.Equal(t, models.AccessTokenGrantWAG, resp.Token.Grant)
	assert.JSONEq(t, identity, resp.Token.Identity)
	assert.Equal(t, clientID, resp.Client.ClientId)

	// Each change is made with a raw update, which runs no hooks, and undone.
	for name, tc := range map[string]struct {
		table, column string
		id            uint
		value, before any
		refusal       string
	}{
		"agent suspended":         {"apps", "agent_status", agent.ID, models.AgentStatusSuspended, models.AgentStatusActive, "suspended or revoked"},
		"agent revoked":           {"apps", "agent_status", agent.ID, models.AgentStatusRevoked, models.AgentStatusActive, "suspended or revoked"},
		"App is no agent":         {"apps", "kind", agent.ID, models.AppKindApp, models.AppKindAgent, "suspended or revoked"},
		"binding pending":         {"app_token_bindings", "approval_status", binding.ID, models.TokenBindingPending, models.TokenBindingApproved, "not approved"},
		"binding rejected":        {"app_token_bindings", "approval_status", binding.ID, models.TokenBindingRejected, models.TokenBindingApproved, "not approved"},
		"bound to another App":    {"app_token_bindings", "app_id", binding.ID, other.ID, agent.ID, "no longer bound"},
		"binding missing":         {"app_token_bindings", "client_id", binding.ID, "agent-2", "agent-1", "no longer bound"},
		"another tenant's":        {"app_token_bindings", "tenant_id", binding.ID, "elsewhere", "https://idp.example", "no longer bound"},
		"binding of another kind": {"app_token_bindings", "kind", binding.ID, models.AppBindingTokenSubject, models.AppBindingTokenClient, "no longer bound"},
		"issuer disabled":         {"token_issuers", "enabled", issuer.ID, false, true, "no longer accepts"},
		"WAG switched off":        {"token_issuers", "accept_wag", issuer.ID, false, true, "no longer accepts"},
		"identity not valid":      {"access_tokens", "identity", token.ID, "{", identity, "identity is not valid"},
		"identity has no binding": {"access_tokens", "identity", token.ID, `{"actor":{"id":"agent-1","verification":"verified"}}`, identity, "identity is not valid"},
	} {
		t.Run(name, func(t *testing.T) {
			set := func(v any) {
				require.NoError(t, db.Exec("UPDATE "+tc.table+" SET "+tc.column+" = ? WHERE id = ?", v, tc.id).Error)
			}
			set(tc.value)
			resp := validate(t)
			assert.False(t, resp.Valid)
			assert.True(t, resp.TokenRefused)
			assert.Contains(t, resp.ErrorMessage, tc.refusal)
			set(tc.before)
			resp = validate(t)
			require.True(t, resp.Valid, resp.ErrorMessage)
		})
	}
}
