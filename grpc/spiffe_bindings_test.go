package grpc

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func spiffeAgent(t *testing.T, db *gorm.DB, name, ns, spiffeID string) (*models.App, *models.AppTokenBinding) {
	t.Helper()
	app := &models.App{Name: name, Namespace: ns, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(app).Error)
	b := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingSPIFFE, ClientID: spiffeID, ApprovalStatus: models.TokenBindingApproved}
	require.NoError(t, db.Create(b).Error)
	return app, b
}

// TAS-84 znqr.401: the live SPIFFE bindings of a namespace travel whole on a
// full table and on a delta when they changed, and their hash on every
// heartbeat. Everything that ends a token client's access takes a binding off
// the list, and so does its trust domain disabled or deleted.
func TestSPIFFEBindingsOnTheTokenBindingStream(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	domain := &models.SPIFFETrustDomain{Name: "Org", TrustDomain: "example.org", Audiences: []string{"gw"}, StaticBundle: "{}", Enabled: true}
	require.NoError(t, db.Create(domain).Error)
	const id = "spiffe://example.org/bot"
	owner := &models.User{Email: "owner@example.com", Name: "owner"}
	require.NoError(t, db.Create(owner).Error)
	cred := &models.Credential{KeyID: "k", Secret: "s", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app, binding := spiffeAgent(t, db, "bot", "", id)
	require.NoError(t, db.Model(app).UpdateColumns(map[string]any{"user_id": owner.ID, "credential_id": cred.ID}).Error)
	other, _ := spiffeAgent(t, db, "other", "", "spiffe://elsewhere.example/bot")
	spiffeAgent(t, db, "eu", "eu", "spiffe://example.org/eu")
	plain, _ := spiffeAgent(t, db, "not an agent", "", "spiffe://example.org/plain")
	require.NoError(t, db.Model(plain).UpdateColumn("kind", models.AppKindApp).Error)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	n := 0
	next := func() *pb.TokenBindingTable {
		t.Helper()
		n++
		require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == n }, 5*time.Second, 10*time.Millisecond)
		return tokenBindingMessages(stream)[n-1]
	}
	list := func(msg *pb.TokenBindingTable) map[string]uint32 {
		out := map[string]uint32{}
		for _, b := range msg.SpiffeBindings.GetBindings() {
			out[b.SpiffeId] = b.AppId
		}
		return out
	}
	live := map[string]uint32{id: uint32(app.ID)}
	first := next()
	require.True(t, first.Full)
	assert.Equal(t, live, list(first), "of an agent, an enabled trust domain, in this namespace")
	heartbeat(stream, "edge-1")
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if hb := m.GetHeartbeatResponse(); hb != nil {
				return hb.SpiffeBindingsHash == tokenbinding.SPIFFEBindingsHash(first.SpiffeBindings.Bindings)
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	col := func(model any, column string, value any) func() {
		return func() { require.NoError(t, db.Model(model).UpdateColumn(column, value).Error) }
	}
	// An agent that is there and not served is on the suspended list as well,
	// so its SPIFFE ID is refused as agent_suspended, like its token client.
	suspended := []string{"the App switched off", "suspended", "revoked", "the credential switched off", "the owner disabled"}
	for name, change := range map[string][2]func(){
		"the App switched off": {col(app, "is_active", false), col(app, "is_active", true)},
		"suspended":            {col(app, "agent_status", models.AgentStatusSuspended), col(app, "agent_status", models.AgentStatusActive)},
		"revoked":              {col(app, "agent_status", models.AgentStatusRevoked), col(app, "agent_status", models.AgentStatusActive)},
		"the App deleted": {func() { require.NoError(t, db.Delete(app).Error) },
			func() { require.NoError(t, db.Unscoped().Model(app).UpdateColumn("deleted_at", nil).Error) }},
		"the credential switched off": {col(cred, "active", false), col(cred, "active", true)},
		"the owner disabled":          {col(owner, "disabled", true), col(owner, "disabled", false)},
		"the binding not approved":    {col(binding, "approval_status", models.TokenBindingPending), col(binding, "approval_status", models.TokenBindingApproved)},
		"the trust domain disabled":   {col(domain, "enabled", false), col(domain, "enabled", true)},
		"the trust domain renamed":    {col(domain, "trust_domain", "example.net"), col(domain, "trust_domain", "example.org")},
	} {
		change[0]()
		server.tokenBindingsChanged()
		off := next()
		assert.False(t, off.Full, name)
		require.NotNil(t, off.SpiffeBindings, "%s: sent, and empty", name)
		assert.Empty(t, list(off), name)
		require.True(t, off.AgentStatusSet, name)
		if slices.Contains(suspended, name) {
			assert.Equal(t, []uint32{uint32(app.ID)}, off.SuspendedAgentApps, name)
		} else {
			assert.Empty(t, off.SuspendedAgentApps, name)
		}
		change[1]()
		server.tokenBindingsChanged()
		assert.Equal(t, live, list(next()), "%s, undone", name)
	}

	// Moved to another agent.
	require.NoError(t, db.Model(binding).UpdateColumn("app_id", other.ID).Error)
	server.tokenBindingsChanged()
	assert.Equal(t, map[string]uint32{id: uint32(other.ID)}, list(next()))

	// Another change does not resend them.
	require.NoError(t, db.Model(other).UpdateColumn("name", "renamed").Error)
	server.tokenBindingsChanged()
	renamed := next()
	assert.True(t, renamed.AgentsSet)
	assert.Nil(t, renamed.SpiffeBindings)

	// None: a full table has an empty list, and an edge is not made to ask.
	require.NoError(t, db.Delete(domain).Error)
	server.tokenBindingsChanged()
	assert.Empty(t, list(next()))
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_TokenBindingRequest{TokenBindingRequest: &pb.TokenBindingTableRequest{}}}
	full := next()
	assert.True(t, full.Full)
	assert.NotNil(t, full.SpiffeBindings, "sent, and empty")
	assert.Empty(t, list(full))
	assert.Equal(t, tokenbinding.SPIFFEBindingsHash(nil), server.heartbeatTokenState("default").spiffeHash)
}

// Without an agent bound to a SPIFFE ID nothing more is read.
func TestLiveSPIFFEBindings_NoneAreFree(t *testing.T) {
	db := setupTestDB(t)
	require.NoError(t, db.Create(&models.App{Name: "bot", IsActive: true, Kind: models.AppKindAgent}).Error)
	agents, err := namespaceAgentApps(db, "default")
	require.NoError(t, err)
	queries := 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("count", func(*gorm.DB) { queries++ }))
	got, err := liveSPIFFEBindings(db, "default", agents)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Zero(t, queries)
}

// An unlicensed namespace's edges are sent none, like token clients.
func TestSPIFFEBindings_UnlicensedNamespace(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	require.NoError(t, db.Create(&models.SPIFFETrustDomain{Name: "Org", TrustDomain: "example.org", Audiences: []string{"gw"}, StaticBundle: "{}", Enabled: true}).Error)
	spiffeAgent(t, db, "bot", "", "spiffe://example.org/bot")
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	for ns, want := range map[string]int{"team-a": 1, "team-b": 0} {
		state, err := server.namespaceTokenState(ns)
		require.NoError(t, err)
		assert.Len(t, state.spiffe, want, ns)
		assert.Equal(t, tokenbinding.SPIFFEBindingsHash(state.spiffe), state.spiffeHash, ns)
	}
}
