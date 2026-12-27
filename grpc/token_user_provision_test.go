package grpc

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type fakeTokenUserResolver struct {
	mu   sync.Mutex
	reqs []services.TokenUserRequest
}

func (f *fakeTokenUserResolver) ResolveTokenUser(_ context.Context, req services.TokenUserRequest) (*services.TokenUserResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return &services.TokenUserResult{Status: services.TokenUserNotProvisioned, Reason: "test"}, nil
}

func (f *fakeTokenUserResolver) asked() []services.TokenUserRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]services.TokenUserRequest(nil), f.reqs...)
}

// fakeUserTokens is the hub's token validation for the tests. Tokens:
//
//	valid:<subject>:<client>  verified, with <subject>@example.test as email
//	forged                    a bad signature
//	other:<subject>           verified, but against another issuer
//	cc:<client>               a client-credentials token (no subject)
//	entra:<subject>:<client>  valid, without the claims that identify an agent
//	                          (UnprovenAgent)
type fakeUserTokens struct {
	mu     sync.Mutex
	tokens []string
}

func (f *fakeUserTokens) ValidateUserToken(_ context.Context, token string, issuerID uint) (*tokenauth.Result, error) {
	f.mu.Lock()
	f.tokens = append(f.tokens, token)
	f.mu.Unlock()
	parts := strings.Split(token, ":")
	verified := func(subject, client string) *authidentity.IdentityContext {
		return &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: subject, Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: client}}
	}
	switch {
	case len(parts) == 3 && parts[0] == "entra":
		res, err := f.valid(issuerID, verified(parts[1], parts[2]))
		res.UnprovenAgent = &tokenauth.UnprovenAgent{ClientID: parts[2], Detail: "the token lacks xms_act_fct"}
		return res, err
	case len(parts) == 3 && parts[0] == "valid":
		return f.valid(issuerID, verified(parts[1], parts[2]))
	case len(parts) == 2 && parts[0] == "other":
		return &tokenauth.Result{IssuerID: issuerID + 1, ClientID: "cli", Identity: verified(parts[1], "cli")}, nil
	case len(parts) == 2 && parts[0] == "cc":
		return &tokenauth.Result{IssuerID: issuerID, ClientID: parts[1], Identity: &authidentity.IdentityContext{Client: &authidentity.Client{ID: parts[1]}}}, nil
	}
	return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonBadSignature}
}

func (*fakeUserTokens) valid(issuerID uint, id *authidentity.IdentityContext) (*tokenauth.Result, error) {
	subject := id.Subject.ID
	return &tokenauth.Result{IssuerID: issuerID, ClientID: id.Client.ID, Identity: id,
		Claims: map[string]any{"email": subject + "@example.test", "name": strings.ToUpper(subject), "groups": []any{"eng"}}}, nil
}

func (f *fakeUserTokens) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...)
}

func jitIssuer(t *testing.T, db *gorm.DB) *models.TokenIssuer {
	t.Helper()
	issuer := bindingIssuer(t, db)
	require.NoError(t, db.Model(issuer).Update("jit_provisioning", true).Error)
	issuer.JITProvisioning = true
	return issuer
}

func usersWithEmail(t *testing.T, db *gorm.DB, email string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.User{}).Where("email = ?", email).Count(&n).Error)
	return n
}

// TAS-84 znqr.27: an edge's request to provision a user carries the token,
// and the hub validates it itself before it runs ResolveTokenUser, reading
// the user's claims from what it verified. A forged token creates no user.
// The request is taken off the edge's stream: its token never reaches the
// hub's event bus (plugins, webhooks, other replicas).
func TestEdgeTokenUserProvisioningValidatesTheToken(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	issuer := jitIssuer(t, db)
	tokens := &fakeUserTokens{}
	server.SetTokenUserResolver(services.NewService(db), tokens)

	var onBus sync.Map
	server.eventBus.SubscribeAll(func(ev eventbridge.Event) { onBus.Store(ev.Topic, true) })

	registerEdge(t, server, "edge-1", "default")
	stream := newFakeEdgeStream()
	defer stream.cancel()
	go func() { _ = server.SubscribeToChanges(stream) }()
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: "edge-1", EdgeNamespace: "default", Version: "test"}}}
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if m.GetRegistrationResponse() != nil {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "stream registration")
	ask := func(token string) {
		payload, err := json.Marshal(tokenauth.UserProvisionRequest{IssuerID: issuer.ID, Token: "Bearer " + token})
		require.NoError(t, err)
		stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
			Id: token, Topic: tokenauth.UserProvisionTopic, Origin: "edge-1", Dir: int32(eventbridge.DirUp), Payload: payload}}}
	}

	ask("forged")
	require.Eventually(t, func() bool { return len(tokens.seen()) == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, []string{"forged"}, tokens.seen(), "the hub validates the token the edge sent")
	var users int64
	require.NoError(t, db.Model(&models.User{}).Count(&users).Error)
	assert.Zero(t, users, "a refused token creates no user")

	ask("valid:00u-carol:cli-x")
	require.Eventually(t, func() bool { return usersWithEmail(t, db, "00u-carol@example.test") == 1 }, 5*time.Second, 10*time.Millisecond,
		"a valid token's user is created from the claims the hub verified")
	// The link is written after the user.
	require.Eventually(t, func() bool {
		_, err := models.FindExternalIdentity(db, issuer.ID, "00u-carol")
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "and linked to its subject")

	_, seen := onBus.Load(tokenauth.UserProvisionTopic)
	assert.False(t, seen, "the request never reaches the event bus")
}

// The hub refuses, without resolving: an issuer without just-in-time
// provisioning (the token is not even validated), a token the hub verifies
// against another issuer, a token with no user subject, and a subject
// linked already. Without a validator (the Community Edition) every
// request is dropped.
func TestEdgeTokenUserProvisioningRefusals(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	r := &fakeTokenUserResolver{}
	tokens := &fakeUserTokens{}
	server.SetTokenUserResolver(r, tokens)
	ask := func(token string) {
		payload, err := json.Marshal(tokenauth.UserProvisionRequest{IssuerID: issuer.ID, Token: token})
		require.NoError(t, err)
		server.handleTokenUserProvisionFrame("edge-1", "", payload)
	}

	ask("valid:00u-bob:cli-x")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, tokens.seen(), "just-in-time provisioning off: not validated")
	assert.Empty(t, r.asked())

	require.NoError(t, db.Model(issuer).Updates(map[string]any{"jit_provisioning": true, "groups_claim": "groups"}).Error)
	for _, token := range []string{"other:00u-bob", "cc:cli-x", "valid:cli-x:cli-x", "valid:00u-alice:cli-x", "forged", ""} {
		ask(token)
	}
	require.Eventually(t, func() bool { return len(tokens.seen()) == 5 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, r.asked(), "none of them is resolved")

	ask("valid:00u-carol:cli-x")
	require.Eventually(t, func() bool { return len(r.asked()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-carol", Email: "00u-carol@example.test", Name: "00U-CAROL", Groups: []string{"eng"}},
		r.asked()[0], "the claims are the verified token's, under the issuer's claim names")

	server.SetTokenUserResolver(r, nil)
	ask("valid:00u-dave:cli-x")
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, tokens.seen(), 6, "without a validator nothing is validated")
	assert.Len(t, r.asked(), 1, "nor resolved")
}

// A token without the claims that identify an agent is refused when its client
// is bound as an Entra agent, and resolved for any other client.
func TestEdgeTokenUserProvisioning_UnprovenAgent(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	issuer := jitIssuer(t, db)
	for client, tc := range map[string]struct {
		app, kind, status string
		issuer            uint
		namespace         string
		deleted           bool
	}{
		"agent-app":     {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID},
		"local-app":     {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID, namespace: models.DefaultNamespace},
		"token-app":     {app: models.AppKindAgent, kind: models.AppBindingTokenClient, status: models.TokenBindingApproved, issuer: issuer.ID},
		"elsewhere-app": {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID + 1},
		// This edge does not get these (namespaceAgentApps).
		"ordinary-app": {kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID},
		"pending-app":  {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingPending, issuer: issuer.ID},
		"foreign-app":  {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID, namespace: "eu"},
		"deleted-app":  {app: models.AppKindAgent, kind: models.AppBindingEntraAgent, status: models.TokenBindingApproved, issuer: issuer.ID, deleted: true},
	} {
		app := &models.App{Name: client, IsActive: true, Kind: tc.app, Namespace: tc.namespace}
		require.NoError(t, db.Create(app).Error)
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: tc.kind, IssuerID: tc.issuer, TenantID: "bound-tenant", ClientID: client, ApprovalStatus: tc.status}).Error)
		if tc.deleted { // the binding is left
			require.NoError(t, db.Delete(app).Error)
		}
	}
	r, tokens := &fakeTokenUserResolver{}, &fakeUserTokens{}
	server.SetTokenUserResolver(r, tokens)
	ask := func(token string) {
		payload, err := json.Marshal(tokenauth.UserProvisionRequest{IssuerID: issuer.ID, Token: token})
		require.NoError(t, err)
		server.handleTokenUserProvisionFrame("edge-1", "", payload)
	}
	ask("entra:00u-bob:agent-app")
	ask("entra:00u-bob:local-app")
	// A request holds its slot until it is done.
	require.Eventually(t, func() bool { return len(server.tokenUserProvision.Load().slots) == 0 }, 5*time.Second, 10*time.Millisecond)
	assert.Len(t, tokens.seen(), 2)
	assert.Empty(t, r.asked())

	for i, token := range []string{"entra:00u-carol:cli-x", "entra:00u-dave:token-app", "valid:00u-erin:agent-app", "entra:00u-fay:elsewhere-app",
		"entra:00u-gil:ordinary-app", "entra:00u-hal:pending-app", "entra:00u-ida:foreign-app", "entra:00u-jon:deleted-app"} {
		ask(token)
		require.Eventually(t, func() bool { return len(r.asked()) == i+1 }, 5*time.Second, 10*time.Millisecond, token)
	}
	for _, asked := range r.asked() {
		assert.NotEqual(t, "00u-bob", asked.Subject)
	}
}

// An issuer with just-in-time provisioning on tells edges so; one without
// it sends nothing new, so its checksum is the one it had.
func TestSnapshotTokenIssuersJITProvisioning(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	jit := &models.TokenIssuer{Name: "JIT", Slug: "jit", IssuerURL: "https://jit.example.com", Enabled: true, JITProvisioning: true}
	plain := &models.TokenIssuer{Name: "Plain", Slug: "plain", IssuerURL: "https://plain.example.com", Enabled: true}
	require.NoError(t, db.Create(jit).Error)
	require.NoError(t, db.Create(plain).Error)

	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.TokenIssuers, 2)
	assert.True(t, snap.TokenIssuers[0].JitProvisioning)
	assert.False(t, snap.TokenIssuers[1].JitProvisioning)
}

// Visor on #1677: an edge in an unlicensed namespace gets no issuers or
// user links, and its provision requests are dropped before the token is
// validated (as ProvisionTokenClient refuses it).
func TestEdgeTokenUserProvisioningUnlicensedNamespace(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	require.NoError(t, db.Model(issuer).Updates(map[string]any{"jit_provisioning": true, "groups_claim": "groups"}).Error)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	r := &fakeTokenUserResolver{}
	tokens := &fakeUserTokens{}
	server.SetTokenUserResolver(r, tokens)
	ask := func(namespace, token string) {
		payload, err := json.Marshal(tokenauth.UserProvisionRequest{IssuerID: issuer.ID, Token: token})
		require.NoError(t, err)
		server.handleTokenUserProvisionFrame("edge-1", namespace, payload)
	}

	ask("team-b", "valid:00u-bob:cli-x")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, tokens.seen(), "unlicensed: not even validated")
	assert.Empty(t, r.asked())

	ask("team-a", "valid:00u-bob:cli-x")
	require.Eventually(t, func() bool { return len(r.asked()) == 1 }, 5*time.Second, 10*time.Millisecond, "licensed: resolved")
}
