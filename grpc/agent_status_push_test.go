package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// TAS-124: the suspended agent Apps of an edge's namespace travel with
// every token binding table message, full or delta, and their hash on
// every heartbeat. Suspending an agent App that has only a key (the table
// does not change) still reaches the edge, as an empty delta carrying the
// new list, within the push.
func TestSuspendedAgentAppsOnTheTokenBindingStream(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)

	agent := func(name, ns, status string) *models.App {
		a := &models.App{Name: name, Namespace: ns, IsActive: true, Kind: models.AppKindAgent}
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Model(a).UpdateColumn("agent_status", status).Error)
		return a
	}
	suspended := agent("suspended", "", models.AgentStatusSuspended)
	revoked := agent("revoked", "default", models.AgentStatusRevoked)
	agent("active", "", models.AgentStatusActive)
	agent("elsewhere", "eu", models.AgentStatusSuspended)
	keyOnly := agent("key-only", "", models.AgentStatusActive)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 1 }, 5*time.Second, 10*time.Millisecond)
	first := tokenBindingMessages(stream)[0]
	assert.True(t, first.Full)
	assert.True(t, first.AgentStatusSet)
	assert.True(t, first.AgentAppsSet, "the bound agents travel with every table (none bound here)")
	assert.Empty(t, first.AgentApps)
	want := tokenbinding.AgentStatus([]uint32{uint32(suspended.ID), uint32(revoked.ID)})
	assert.Equal(t, want, first.SuspendedAgentApps, "the namespace's suspended and revoked agents, global ones included")

	heartbeat(stream, "edge-1")
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if hb := m.GetHeartbeatResponse(); hb != nil {
				return hb.AgentStatusHash == tokenbinding.AgentStatusHash(want)
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	// A key-only agent suspended: the table is the same, the list is not.
	require.NoError(t, models.SetAgentStatus(db, keyOnly.ID, models.AgentStatusSuspended))
	ev, err := eventbridge.NewEvent(topicAppUpdated, "control", eventbridge.DirLocal, map[string]any{})
	require.NoError(t, err)
	server.eventBus.Publish(ev)
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 2 }, 5*time.Second, 20*time.Millisecond)
	delta := tokenBindingMessages(stream)[1]
	assert.False(t, delta.Full)
	assert.Empty(t, delta.Bindings)
	assert.Empty(t, delta.Removed)
	assert.Equal(t, first.Hash, delta.Hash, "the table is unchanged")
	assert.True(t, delta.AgentStatusSet)
	assert.True(t, delta.AgentAppsSet, "and with every delta")
	assert.Equal(t, tokenbinding.AgentStatus([]uint32{uint32(suspended.ID), uint32(revoked.ID), uint32(keyOnly.ID)}), delta.SuspendedAgentApps)

	// Nothing changed: nothing is sent.
	<-server.pushTokenBindings()
	assert.Len(t, tokenBindingMessages(stream), 2)

	// Asked for (a heartbeat hash mismatch): the full table carries the list.
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_TokenBindingRequest{TokenBindingRequest: &pb.TokenBindingTableRequest{Hash: "stale"}}}
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 3 }, 5*time.Second, 10*time.Millisecond)
	again := tokenBindingMessages(stream)[2]
	assert.True(t, again.Full)
	assert.Equal(t, delta.SuspendedAgentApps, again.SuspendedAgentApps)
}

// An unlicensed namespace's edges get the empty binding table but the real
// suspended agent Apps: the list replaces the snapshot's statuses on the
// edge, so an empty one would reactivate agents the snapshot has
// suspended. (znqr.166)
func TestSuspendedAgentAppsReachUnlicensedNamespaces(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)

	agent := &models.App{Name: "agent-b", Namespace: "team-b", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(agent).Error)
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusSuspended))
	require.False(t, server.namespaceLicensed("team-b"))

	want := []uint32{uint32(agent.ID)}
	assert.Equal(t, tokenbinding.Table{}.Hash(), server.tokenBindingHash("team-b"), "unlicensed: still the empty table")
	assert.Equal(t, tokenbinding.AgentStatusHash(want), server.agentStatusHash("team-b"), "unlicensed: the real list's hash")

	unlicensed := newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["b"] = &EdgeInstanceConnection{EdgeID: "b", Namespace: "team-b", Stream: unlicensed, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()
	<-server.pushTokenBindings()
	msgs := tokenBindingMessages(unlicensed)
	require.Len(t, msgs, 1)
	assert.Empty(t, msgs[0].Bindings)
	assert.True(t, msgs[0].AgentStatusSet)
	assert.Equal(t, want, msgs[0].SuspendedAgentApps, "the suspended agent is listed, so the edge keeps refusing it")
}

// The bound agent Apps are tracked like the table: a change to them alone
// (the table's hash the same) is sent as an empty delta carrying the list.
func TestBoundAgentAppsChangeIsPushed(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	bindingIssuer(t, db)
	app := &models.App{Name: "bound", IsActive: true}
	require.NoError(t, db.Create(app).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: "cli", ApprovalStatus: models.TokenBindingApproved}).Error)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 1 }, 5*time.Second, 10*time.Millisecond)
	first := tokenBindingMessages(stream)[0]
	require.Len(t, first.Bindings, 1)
	assert.Empty(t, first.AgentApps)

	require.NoError(t, db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
	server.tokenBindingsChanged()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 2 }, 5*time.Second, 20*time.Millisecond)
	delta := tokenBindingMessages(stream)[1]
	assert.Equal(t, first.Hash, delta.Hash, "the table is unchanged")
	assert.True(t, delta.AgentAppsSet)
	assert.Equal(t, []uint32{uint32(app.ID)}, delta.AgentApps)
}
