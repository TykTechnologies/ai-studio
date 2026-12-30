package grpc

import (
	"context"
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeProvisioner answers as configured and records what it was asked.
type fakeProvisioner struct {
	asked  []tokenauth.ProvisionRequest
	answer func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error)
}

func (f *fakeProvisioner) ProvisionClient(_ context.Context, req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
	f.asked = append(f.asked, req)
	return f.answer(req)
}

// tokenClientApp creates an active App with an active key, bound to client
// with status.
func tokenClientApp(t *testing.T, db *gorm.DB, client, namespace, status string) *models.App {
	t.Helper()
	app := &models.App{Name: client, IsActive: true, Namespace: namespace}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: client, ApprovalStatus: status}).Error)
	return app
}

func provisionRequest(client string, permissions ...string) *pb.ProvisionTokenClientRequest {
	return &pb.ProvisionTokenClientRequest{IssuerId: 1, TenantId: "t", ClientId: client, Permissions: permissions}
}

// ProvisionTokenClient (TAS-51): a live client is READY with its App (an
// edge that does not hold the App stores it); a client whose App awaits
// approval is PENDING; without a provisioner nothing is created; anything
// not live for the edge's namespace is REFUSED.
func TestProvisionTokenClient_BoundClients(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	live := tokenClientApp(t, db, "live", "", models.TokenBindingApproved)
	tokenClientApp(t, db, "pending", "", models.TokenBindingPending)
	tokenClientApp(t, db, "elsewhere", "eu", models.TokenBindingApproved)
	tokenClientApp(t, db, "rejected", "", models.TokenBindingRejected)
	off := tokenClientApp(t, db, "switched off", "", models.TokenBindingApproved)
	require.NoError(t, off.DeactivateCredential(db))
	ctx := edgeCtx("default")

	resp, err := server.ProvisionTokenClient(ctx, provisionRequest("live"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status)
	assert.Equal(t, uint32(live.ID), resp.AppId)
	require.NotNil(t, resp.App, "the App travels with the answer")
	assert.Equal(t, uint32(live.ID), resp.App.Id)

	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("pending"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, resp.Status)
	assert.Zero(t, resp.AppId, "the App's ID stays on the hub")
	assert.Nil(t, resp.App)

	for _, client := range []string{"elsewhere", "rejected", "switched off", "unbound", ""} {
		resp, err = server.ProvisionTokenClient(ctx, provisionRequest(client, "support"))
		require.NoError(t, err)
		assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status, client)
		assert.Nil(t, resp.App, client)
	}
	var n int64
	require.NoError(t, db.Model(&models.App{}).Count(&n).Error)
	assert.EqualValues(t, 5, n, "nothing is provisioned without a provisioner")
}

// A rejected binding is refused by the binding lookup itself, not taken
// for approved and left to a later liveness check.
func TestBoundTokenClient_RejectedIsRefused(t *testing.T) {
	_, db := setupTestServer(t, nil)
	app := tokenClientApp(t, db, "rejected", "", models.TokenBindingRejected)
	res, err := boundTokenClient(db, tokenbinding.Key{IssuerID: 1, TenantID: "t", ClientID: "rejected"})
	require.NoError(t, err)
	assert.Equal(t, tokenauth.ProvisionRefused, res.Status)
	assert.Equal(t, app.ID, res.AppID)
	assert.Contains(t, res.Reason, "rejected")
}

// With a provisioner, a client the hub cannot answer for from its binding
// is the provisioner's, given the token's permissions; the answer is READY
// only once the binding is live for the edge's namespace.
func TestProvisionTokenClient_Provisioner(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	prov := &fakeProvisioner{}
	server.SetTokenClientProvisioner(prov)
	ctx := edgeCtx("default")

	// A new client provisioned live.
	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "", models.TokenBindingApproved)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: app.ID}, nil
	}
	resp, err := server.ProvisionTokenClient(ctx, provisionRequest("new", "support", "billing"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status)
	require.NotNil(t, resp.App)
	require.Len(t, prov.asked, 1)
	assert.Equal(t, tokenauth.ProvisionRequest{IssuerID: 1, TenantID: "t", ClientID: "new", Permissions: []string{"support", "billing"}}, prov.asked[0])

	// Already live: the provisioner is not asked.
	_, err = server.ProvisionTokenClient(ctx, provisionRequest("new", "support"))
	require.NoError(t, err)
	assert.Len(t, prov.asked, 1)

	// Ready, but the App is another namespace's.
	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "eu", models.TokenBindingApproved)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: app.ID}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("eu-client", "support"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)

	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "", models.TokenBindingPending)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: app.ID}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("gated", "admin"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, resp.Status)
	assert.Zero(t, resp.AppId)

	// Pending, but the App is another namespace's: refused as not live
	// here, saying nothing about it.
	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "eu", models.TokenBindingPending)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: app.ID}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("eu-gated", "admin"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)
	assert.Zero(t, resp.AppId)

	prov.answer = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionRefused, Reason: "no template mapping matches"}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("nobody", "nothing"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)
	assert.Equal(t, "no template mapping matches", resp.Reason)

	prov.answer = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return nil, errors.New("database down")
	}
	_, err = server.ProvisionTokenClient(ctx, provisionRequest("broken", "support"))
	assert.Equal(t, codes.Internal, status.Code(err))
}

// A client pending in one namespace is PENDING only to that namespace's
// edges (and any for a global App); an edge in another namespace is
// REFUSED and learns nothing about the App. (Visor on #1286)
func TestProvisionTokenClient_PendingIsNamespaced(t *testing.T) {
	server, db := setupTestServer(t, nil)
	server.edgeManagementService = passthroughNamespaces{} // Enterprise: namespaces kept
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	tokenClientApp(t, db, "a-client", "team-a", models.TokenBindingPending)
	for _, ns := range []string{"team-a", "team-b"} {
		require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-" + ns, Namespace: ns}).Error)
	}
	ask := func(edgeNamespace string) *pb.ProvisionTokenClientResponse {
		req := provisionRequest("a-client")
		req.EdgeId, req.EdgeNamespace = "edge-"+edgeNamespace, edgeNamespace
		resp, err := server.ProvisionTokenClient(edgeCtx(edgeNamespace), req)
		require.NoError(t, err)
		return resp
	}

	resp := ask("team-b")
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)
	assert.Zero(t, resp.AppId)
	assert.Equal(t, "the client's App is not live for this edge's namespace", resp.Reason)

	resp = ask("team-a")
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, resp.Status)
	assert.Zero(t, resp.AppId)
}

// TAS-84 znqr.25: the binding says its App is an agent, on the binding
// stream (agent_apps, whole with every table) and in a READY answer, so an
// edge narrows the agent's tokens acting for a user without waiting for
// the snapshot that lists the agent.
func TestBoundAgentAppsTravelWithTheBindings(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	agent := &models.App{Name: "agent", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(agent).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, IssuerID: 1, TenantID: "t", ClientID: "agent-cli", ApprovalStatus: models.TokenBindingApproved}).Error)
	unbound := &models.App{Name: "unbound agent", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(unbound).Error)
	plain := tokenClientApp(t, db, "plain-cli", "", models.TokenBindingApproved)

	state, err := server.readTokenState(models.DefaultNamespace)
	require.NoError(t, err)
	assert.Equal(t, []uint32{uint32(agent.ID)}, state.agentApps, "the bound agents only")

	ctx := edgeCtx("default")
	resp, err := server.ProvisionTokenClient(ctx, provisionRequest("agent-cli"))
	require.NoError(t, err)
	require.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status)
	assert.True(t, resp.Agent)
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("plain-cli"))
	require.NoError(t, err)
	assert.Equal(t, uint32(plain.ID), resp.AppId)
	assert.False(t, resp.Agent)
}

// A request for an agent App (TAS-84 znqr.575) is READY with the App while it
// is a live agent of the edge's namespace, and REFUSED otherwise. It never
// provisions anything.
func TestProvisionTokenClient_AgentApp(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	server.SetTokenClientProvisioner(&fakeProvisioner{answer: func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		t.Error("the provisioner was asked")
		return nil, errors.New("asked")
	}})
	agent := func(name string, change map[string]any) *models.App {
		t.Helper()
		app := &models.App{Name: name, IsActive: true}
		require.NoError(t, app.Create(db))
		require.NoError(t, app.ActivateCredential(db))
		values := map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}
		for k, v := range change {
			values[k] = v
		}
		require.NoError(t, db.Model(app).UpdateColumns(values).Error)
		return app
	}
	ask := func(id uint, namespace string) *pb.ProvisionTokenClientResponse {
		t.Helper()
		resp, err := server.ProvisionTokenClient(edgeCtx(namespace), &pb.ProvisionTokenClientRequest{AgentAppId: uint32(id)})
		require.NoError(t, err)
		return resp
	}

	live := agent("live", nil)
	resp := ask(live.ID, "default")
	require.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status, resp.Reason)
	assert.True(t, resp.Agent)
	assert.Equal(t, uint32(live.ID), resp.AppId)
	require.NotNil(t, resp.App)
	assert.Equal(t, uint32(live.ID), resp.App.Id)

	eu := agent("elsewhere", map[string]any{"namespace": "eu"})
	for _, id := range []uint{eu.ID, live.ID} {
		assert.Equal(t, pb.ProvisionTokenClientResponse_READY, ask(id, "eu").Status, "its own and global agents, for an edge of the namespace")
	}

	disabled := &models.User{Email: "gone@example.com", Name: "gone", Disabled: true}
	require.NoError(t, db.Create(disabled).Error)
	off := agent("its key off", nil)
	require.NoError(t, off.DeactivateCredential(db))
	deleted := agent("deleted", nil)
	require.NoError(t, db.Delete(deleted).Error)
	for name, id := range map[string]uint{
		"suspended":          agent("suspended", map[string]any{"agent_status": models.AgentStatusSuspended}).ID,
		"revoked":            agent("revoked", map[string]any{"agent_status": models.AgentStatusRevoked}).ID,
		"switched off":       agent("switched off", map[string]any{"is_active": false}).ID,
		"another namespace":  eu.ID,
		"its owner disabled": agent("its owner disabled", map[string]any{"user_id": disabled.ID}).ID,
		"no agent":           agent("plain", map[string]any{"kind": models.AppKindApp}).ID,
		"its key off":        off.ID,
		"deleted":            deleted.ID,
		"unknown":            9999,
	} {
		resp := ask(id, "default")
		assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status, name)
		assert.Nil(t, resp.App, name)
	}
}

// An edge asks for an App it serves for a token by its ID: it gets any kind of
// App its namespace has, as it is now, also one that is switched off.
func TestProvisionTokenClient_AppAsItIsNow(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	plain := tokenClientApp(t, db, "plain", "", models.TokenBindingApproved)
	eu := tokenClientApp(t, db, "eu", "eu", models.TokenBindingApproved)
	off := &models.App{Name: "off"}
	require.NoError(t, off.Create(db))
	require.NoError(t, db.Model(off).UpdateColumn("is_active", false).Error) // the column's default is true
	gone := tokenClientApp(t, db, "gone", "", models.TokenBindingApproved)
	require.NoError(t, db.Delete(gone).Error)
	llm := &models.LLM{Name: "Granted", Vendor: models.OPENAI, Active: true}
	require.NoError(t, db.Create(llm).Error)
	require.NoError(t, db.Model(plain).Association("LLMs").Append(llm))

	ask := func(id uint) *pb.ProvisionTokenClientResponse {
		t.Helper()
		resp, err := server.ProvisionTokenClient(edgeCtx("default"), &pb.ProvisionTokenClientRequest{AppId: uint32(id)})
		require.NoError(t, err)
		return resp
	}
	resp := ask(plain.ID)
	require.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status, resp.Reason)
	assert.Equal(t, []uint32{uint32(llm.ID)}, resp.App.LlmIds)
	require.NoError(t, db.Model(plain).Association("LLMs").Clear())
	assert.Empty(t, ask(plain.ID).App.LlmIds)

	resp = ask(off.ID)
	require.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status, resp.Reason)
	assert.False(t, resp.App.IsActive)

	for name, id := range map[string]uint{"another namespace": eu.ID, "deleted": gone.ID, "unknown": 99999} {
		resp = ask(id)
		assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status, name)
		assert.Nil(t, resp.App, name)
		assert.Equal(t, uint32(id), resp.AppId, "%s: tells the edge the question was understood", name)
	}
}
