package services_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// idjagFixture is a Studio with a token issuer that accepts ID-JAGs, a
// confidential client bound to an agent App, and Alice linked to her
// subject at the issuer.
type idjagFixture struct {
	svc    *services.Service
	issuer *models.TokenIssuer
	client *models.OAuthClient
	agent  *models.App
	alice  *models.User
	tokens *services.OAuthTokenService
}

func newIDJAGFixture(t *testing.T, mod func(*models.TokenIssuer)) *idjagFixture {
	t.Helper()
	svc, issuer, _ := newTokenUserService(t, func(i *models.TokenIssuer) {
		i.AcceptIDJAG = true
		if mod != nil {
			mod(i)
		}
	})
	f := &idjagFixture{svc: svc, issuer: issuer, tokens: services.NewOAuthTokenService(svc.DB, time.Hour, 24*time.Hour)}
	owner := newTokenUser(t, svc, "owner@example.com")
	f.alice = newTokenUser(t, svc, "alice@example.com")
	_, err := svc.LinkUserExternalIdentity(f.alice.ID, issuer.ID, "alice-sub")
	require.NoError(t, err)

	f.client = &models.OAuthClient{ClientID: "mcp-client", ClientSecret: "hashed", ClientName: "MCP client",
		TokenEndpointAuthMethod: "client_secret_basic", GrantTypes: ta.JWTBearerGrantType}
	require.NoError(t, svc.DB.Create(f.client).Error)
	f.agent = &models.App{Name: "Support bot", UserID: owner.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, svc.DB.Create(f.agent).Error)
	require.NoError(t, svc.DB.Create(&models.AppTokenBinding{AppID: f.agent.ID, Kind: models.AppBindingOAuthClient,
		ClientID: f.client.ClientID, ApprovalStatus: models.TokenBindingApproved}).Error)
	return f
}

// assertion is a validated ID-JAG for Alice, issued to the fixture's
// client, with overrides.
func (f *idjagFixture) assertion(mod func(*ta.IDJAGResult)) *ta.IDJAGResult {
	a := &ta.IDJAGResult{
		Result: ta.Result{
			IssuerID: f.issuer.ID, IssuerSlug: f.issuer.Slug, ClientID: f.client.ClientID, Subject: "alice-sub",
			Identity: &authidentity.IdentityContext{
				CredentialType: authidentity.CredentialJWT,
				Subject:        &authidentity.Principal{Issuer: f.issuer.IssuerURL, ID: "alice-sub", Verification: authidentity.VerificationVerified, ACR: "mfa"},
				Client:         &authidentity.Client{ID: f.client.ClientID},
			},
		},
		Scope:     "mcp",
		ExpiresAt: time.Now().Add(5 * time.Minute),
		Claims:    map[string]any{"sub": "alice-sub", "email": "alice@example.com"},
	}
	if mod != nil {
		mod(a)
	}
	return a
}

func (f *idjagFixture) issue(t *testing.T, a *ta.IDJAGResult, scope string) (*services.IssuedTokens, *services.IDJAGRefusal) {
	t.Helper()
	issued, refusal, err := f.svc.IssueIDJAGToken(context.Background(), f.tokens, services.IDJAGTokenRequest{
		Client: f.client, Agent: f.agent, Assertion: a, Scope: scope,
	})
	require.NoError(t, err)
	return issued, refusal
}

// TAS-84 znqr.39 (R5): a validated ID-JAG gets an access token for the
// client's Agent App, acting for the subject's Studio user, with the
// ID-JAG's subject and actors stored; no refresh token; never past the
// ID-JAG's exp.
func TestIssueIDJAGToken(t *testing.T) {
	f := newIDJAGFixture(t, nil)
	issued, refusal := f.issue(t, f.assertion(func(a *ta.IDJAGResult) {
		a.Identity.Actor = &authidentity.Principal{Issuer: f.issuer.IssuerURL, ID: "bot", Verification: authidentity.VerificationVerified}
		a.Identity.PriorActors = []authidentity.Principal{{ID: "orchestrator", Verification: authidentity.VerificationVerified}}
	}), "")
	require.Nil(t, refusal)
	assert.NotEmpty(t, issued.AccessToken)
	assert.Empty(t, issued.RefreshToken, "the client presents a new ID-JAG instead")
	assert.Equal(t, "mcp", issued.Scope)
	assert.LessOrEqual(t, issued.ExpiresIn, 5*time.Minute, "never past the ID-JAG's exp")

	tok, err := services.NewAccessTokenService(f.svc.DB).GetValidAccessTokenByToken(issued.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, models.AccessTokenGrantIDJAG, tok.Grant)
	assert.Equal(t, f.alice.ID, tok.UserID, "the subject's Studio user (R12)")
	require.NotNil(t, tok.AppID)
	assert.Equal(t, f.agent.ID, *tok.AppID, "the Agent App, not an App of Alice's")
	assert.Equal(t, f.client.ClientID, tok.ClientID)
	assert.Empty(t, tok.FamilyID)
	var stored models.AccessTokenIdentity
	require.NoError(t, json.Unmarshal([]byte(tok.Identity), &stored))
	assert.Equal(t, "alice-sub", stored.Subject.ID)
	assert.Equal(t, f.issuer.IssuerURL, stored.Subject.Issuer)
	assert.Equal(t, "mfa", stored.Subject.ACR)
	assert.Equal(t, "bot", stored.Actor.ID)
	require.Len(t, stored.PriorActors, 1)

	var refreshes int64
	require.NoError(t, f.svc.DB.Model(&models.RefreshToken{}).Count(&refreshes).Error)
	assert.Zero(t, refreshes)
}

func TestIssueIDJAGTokenRefusals(t *testing.T) {
	f := newIDJAGFixture(t, nil)
	cases := map[string]struct {
		assertion *ta.IDJAGResult
		scope     string
		code      string
	}{
		"issued to another client": {f.assertion(func(a *ta.IDJAGResult) { a.ClientID = "other-client" }), "", "invalid_grant"},
		"no verified subject": {f.assertion(func(a *ta.IDJAGResult) {
			a.Identity.Subject = &authidentity.Principal{ID: "alice-sub", Verification: authidentity.VerificationDeclared}
		}), "", "invalid_grant"},
		"a subject with no Studio user (JIT off)": {f.assertion(func(a *ta.IDJAGResult) { a.Identity.Subject.ID = "bob-sub" }), "", "invalid_grant"},
		"expired by now":                    {f.assertion(func(a *ta.IDJAGResult) { a.ExpiresAt = time.Now().Add(-time.Second) }), "", "invalid_grant"},
		"a scope Studio does not issue":     {f.assertion(func(a *ta.IDJAGResult) { a.Scope = "mcp admin" }), "", "invalid_scope"},
		"more scope than the ID-JAG grants": {f.assertion(nil), "mcp openid", "invalid_scope"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			issued, refusal := f.issue(t, c.assertion, c.scope)
			assert.Nil(t, issued)
			require.NotNil(t, refusal)
			assert.Equal(t, c.code, refusal.Code)
		})
	}
	var n int64
	require.NoError(t, f.svc.DB.Model(&models.AccessToken{}).Count(&n).Error)
	assert.Zero(t, n, "no refusal leaves a token behind")

	t.Run("a disabled Studio user", func(t *testing.T) {
		require.NoError(t, f.svc.DB.Model(f.alice).Update("disabled", true).Error)
		t.Cleanup(func() { f.svc.DB.Model(f.alice).Update("disabled", false) })
		_, refusal := f.issue(t, f.assertion(nil), "")
		require.NotNil(t, refusal)
		assert.Equal(t, "invalid_grant", refusal.Code)
	})

	t.Run("a narrower scope parameter", func(t *testing.T) {
		issued, refusal := f.issue(t, f.assertion(func(a *ta.IDJAGResult) { a.Scope = "mcp openid" }), "mcp")
		require.Nil(t, refusal)
		assert.Equal(t, "mcp", issued.Scope)
	})
}

// With just-in-time provisioning on the issuer, an unlinked subject gets a
// user from the ID-JAG's claims, as a token-authenticated request would.
func TestIssueIDJAGTokenProvisionsJustInTime(t *testing.T) {
	f := newIDJAGFixture(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })
	issued, refusal := f.issue(t, f.assertion(func(a *ta.IDJAGResult) {
		a.Identity.Subject.ID = "carol-sub"
		a.Claims = map[string]any{"sub": "carol-sub", "email": "carol@example.com", "name": "Carol"}
	}), "")
	require.Nil(t, refusal)
	tok, err := services.NewAccessTokenService(f.svc.DB).GetValidAccessTokenByToken(issued.AccessToken)
	require.NoError(t, err)
	var carol models.User
	require.NoError(t, f.svc.DB.First(&carol, tok.UserID).Error)
	assert.Equal(t, "carol@example.com", carol.Email)
	assert.Equal(t, "Carol", carol.Name)
}

// The Agent an ID-JAG token is for: the App the client is bound to, or the
// refusal: unauthorized_client with no binding (even a pending one) or an
// inactive App, agent_suspended for a suspended or revoked agent.
func TestIDJAGAgentApp(t *testing.T) {
	f := newIDJAGFixture(t, nil)
	app, refusal, err := services.IDJAGAgentApp(f.svc.DB, f.client.ClientID)
	require.NoError(t, err)
	require.Nil(t, refusal)
	assert.Equal(t, f.agent.ID, app.ID)

	refused := func(clientID, code string) {
		t.Helper()
		_, refusal, err := services.IDJAGAgentApp(f.svc.DB, clientID)
		require.NoError(t, err)
		require.NotNil(t, refusal)
		assert.Equal(t, code, refusal.Code)
	}
	refused("unbound-client", "unauthorized_client")

	plain := &models.App{Name: "Plain", UserID: f.alice.ID, IsActive: true}
	require.NoError(t, f.svc.DB.Create(plain).Error)
	require.NoError(t, f.svc.DB.Create(&models.AppTokenBinding{AppID: plain.ID, Kind: models.AppBindingOAuthClient,
		ClientID: "plain-client", ApprovalStatus: models.TokenBindingApproved}).Error)
	refused("plain-client", "unauthorized_client")

	pendingAgent := &models.App{Name: "Pending bot", UserID: f.alice.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, f.svc.DB.Create(pendingAgent).Error)
	require.NoError(t, f.svc.DB.Create(&models.AppTokenBinding{AppID: pendingAgent.ID, Kind: models.AppBindingOAuthClient,
		ClientID: "pending-client", ApprovalStatus: models.TokenBindingPending}).Error)
	refused("pending-client", "unauthorized_client")

	require.NoError(t, f.svc.DB.Model(f.agent).Update("is_active", false).Error)
	refused(f.client.ClientID, "unauthorized_client")
	require.NoError(t, f.svc.DB.Model(f.agent).Updates(map[string]any{"is_active": true, "agent_status": models.AgentStatusSuspended}).Error)
	refused(f.client.ClientID, services.IDJAGErrAgentSuspended)
	require.NoError(t, f.svc.DB.Model(f.agent).Update("agent_status", models.AgentStatusRevoked).Error)
	refused(f.client.ClientID, services.IDJAGErrAgentSuspended)
}
