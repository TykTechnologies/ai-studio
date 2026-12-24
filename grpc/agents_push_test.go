package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// .299: the namespace's agent Apps, with what an edge enforces for each,
// travel whole on a full token binding table and on a delta when they
// changed, and their hash on every heartbeat: an edge need not wait for the
// next push of the configuration.
func TestAgentsOnTheTokenBindingStream(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	bindingIssuer(t, db)
	agent := func(name, ns, status string) *models.App {
		a := &models.App{Name: name, Namespace: ns, IsActive: true, Kind: models.AppKindAgent, AgentType: "support", MinAssurance: "jwt"}
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Model(a).UpdateColumn("agent_status", status).Error)
		return a
	}
	bound := agent("bound", "", models.AgentStatusActive)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: bound.ID, IssuerID: 1, TenantID: "t", ClientID: "cli", ApprovalStatus: models.TokenBindingApproved}).Error)
	off := agent("off", "default", models.AgentStatusSuspended)
	agent("elsewhere", "eu", models.AgentStatusActive)
	require.NoError(t, db.Create(&models.App{Name: "ordinary", IsActive: true}).Error)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	next := func(n int) *pb.TokenBindingTable {
		t.Helper()
		require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == n }, 5*time.Second, 10*time.Millisecond)
		return tokenBindingMessages(stream)[n-1]
	}
	first := next(1)
	require.True(t, first.Full)
	require.True(t, first.AgentsSet)
	require.Len(t, first.Agents, 2, "the namespace's agents and the global ones, whatever their status; no ordinary App")
	got := first.Agents[0]
	assert.EqualValues(t, bound.ID, got.AppId)
	assert.Equal(t, []string{"bound", "support", "jwt", models.AgentStatusActive}, []string{got.Name, got.AgentType, got.MinAssurance, got.Status})
	require.Len(t, got.Bindings, 1)
	assert.Equal(t, "cli", got.Bindings[0].Value)
	assert.EqualValues(t, off.ID, first.Agents[1].AppId)
	assert.Equal(t, models.AgentStatusSuspended, first.Agents[1].Status)

	heartbeat(stream, "edge-1")
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if hb := m.GetHeartbeatResponse(); hb != nil {
				return hb.AgentsHash == tokenbinding.AgentsHash(first.Agents)
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	// Each field an edge enforces or records: a change to it alone is sent.
	n := 1
	for column, value := range map[string]string{"min_assurance": "delegated", "name": "renamed", "agent_type": "coding"} {
		require.NoError(t, db.Model(bound).UpdateColumn(column, value).Error)
		server.tokenBindingsChanged()
		n++
		delta := next(n)
		assert.False(t, delta.Full, column)
		assert.Equal(t, first.Hash, delta.Hash, "%s: the table is unchanged", column)
		require.True(t, delta.AgentsSet, column)
		require.Len(t, delta.Agents, 2, column)
		sent := delta.Agents[0]
		require.EqualValues(t, bound.ID, sent.AppId, column)
		assert.Equal(t, value, map[string]string{"min_assurance": sent.MinAssurance, "name": sent.Name, "agent_type": sent.AgentType}[column], column)
	}

	// Switched off: still sent, as suspended and with its binding, so that a
	// token naming it is refused, and on the suspended list with the others.
	require.NoError(t, db.Model(bound).UpdateColumn("is_active", false).Error)
	server.tokenBindingsChanged()
	n++
	inactive := next(n)
	require.Len(t, inactive.Agents, 2)
	assert.EqualValues(t, bound.ID, inactive.Agents[0].AppId)
	assert.Equal(t, models.AgentStatusSuspended, inactive.Agents[0].Status)
	assert.Len(t, inactive.Agents[0].Bindings, 1)
	assert.True(t, inactive.AgentStatusSet)
	assert.ElementsMatch(t, []uint32{uint32(bound.ID), uint32(off.ID)}, inactive.SuspendedAgentApps)
	require.NoError(t, db.Model(bound).UpdateColumn("is_active", true).Error)
	server.tokenBindingsChanged()
	n++
	again := next(n)
	assert.Equal(t, models.AgentStatusActive, again.Agents[0].Status)
	assert.Equal(t, []uint32{uint32(off.ID)}, again.SuspendedAgentApps)

	// A suspended one switched off and on again stays suspended; nothing it
	// is sent as changes, so the edge is sent nothing.
	for _, active := range []bool{false, true} {
		require.NoError(t, db.Model(off).UpdateColumn("is_active", active).Error)
		server.tokenBindingTables.invalidate()
		table, err := server.readBindingState(models.CanonicalNamespace("default"))
		require.NoError(t, err)
		assert.Equal(t, models.AgentStatusSuspended, table.agentCfgs[1].Status, "is_active %v", active)
		assert.Equal(t, []uint32{uint32(off.ID)}, table.agents, "is_active %v", active)
	}

	// A change to the table alone does not resend them.
	plain := &models.App{Name: "plain", IsActive: true}
	require.NoError(t, db.Create(plain).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: plain.ID, IssuerID: 1, TenantID: "t", ClientID: "plain", ApprovalStatus: models.TokenBindingApproved}).Error)
	server.tokenBindingsChanged()
	n++
	delta := next(n)
	assert.Len(t, delta.Bindings, 1)
	assert.False(t, delta.AgentsSet)
	assert.Empty(t, delta.Agents)
}

// Lists and snapshots say when they were read by the database's clock: a
// cached list after its read, a snapshot before its own, so a snapshot
// counts as newer only when it is.
func TestReadTimesOfListsAndSnapshots(t *testing.T) {
	forEachBudgetSyncDB(t, func(t *testing.T, db *gorm.DB) {
		pg := db.Dialector.Name() == "postgres"
		if pg {
			require.NoError(t, models.InitModels(db))
			// This replica's clock is an hour behind the database's.
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.Exec(`CREATE FUNCTION now() RETURNS timestamptz LANGUAGE sql AS $$ SELECT pg_catalog.now() + interval '1 hour' $$`).Error)
			require.NoError(t, db.Exec(`SELECT set_config('search_path', current_schema() || ', pg_catalog', false)`).Error)
		} else {
			db = setupTestDB(t)
		}
		server := tokenAuthServer(t, db)
		t.Cleanup(server.Stop)
		msg := func() *pb.TokenBindingTable {
			t.Helper()
			stream := newFakeEdgeStream()
			require.NoError(t, server.sendTokenBindings(&EdgeInstanceConnection{EdgeID: "e", Namespace: "default", Stream: stream}, stream, true, nil))
			return tokenBindingMessages(stream)[0]
		}
		one := msg()
		require.NotNil(t, one.ReadAt)
		snapshot, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		require.NotNil(t, snapshot.ReadAt)
		if pg {
			assert.WithinDuration(t, time.Now().Add(time.Hour), one.ReadAt.AsTime(), time.Minute)
			assert.WithinDuration(t, time.Now().Add(time.Hour), snapshot.ReadAt.AsTime(), time.Minute)
			assert.WithinDuration(t, time.Now(), snapshot.SnapshotTime.AsTime(), time.Minute, "compared with Apps' creation times")
		}
		two := msg() // from the cache
		assert.True(t, two.ReadAt.AsTime().Equal(one.ReadAt.AsTime()))
		assert.True(t, snapshot.ReadAt.AsTime().After(two.ReadAt.AsTime()))
		server.tokenBindingTables.invalidate()
		assert.True(t, msg().ReadAt.AsTime().After(snapshot.ReadAt.AsTime()))

		sum := snapshot.Checksum
		snapshot, err = server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		assert.Equal(t, sum, snapshot.Checksum, "not part of the checksum")
	})
}

// An unlicensed namespace's edges get no agent Apps (configuration), said
// as an older control plane does: nothing set and no hash, so the edge goes
// by the snapshot it has and the suspended list, and asks for nothing.
func TestAgentsNotSentToUnlicensedNamespaces(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	require.NoError(t, db.Create(&models.App{Name: "agent-b", Namespace: "team-b", IsActive: true, Kind: models.AppKindAgent}).Error)
	require.False(t, server.namespaceLicensed("team-b"))

	assert.Empty(t, server.heartbeatTokenState("team-b").agentCfgsHash)
	assert.NotEmpty(t, server.heartbeatTokenState("team-a").agentCfgsHash)
	stream := newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["b"] = &EdgeInstanceConnection{EdgeID: "b", Namespace: "team-b", Stream: stream, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()
	<-server.pushTokenBindings()
	msgs := tokenBindingMessages(stream)
	require.Len(t, msgs, 1)
	assert.True(t, msgs[0].Full)
	assert.False(t, msgs[0].AgentsSet)
	assert.Empty(t, msgs[0].Agents)
}

// An App sent on demand carries its agent entry, so an edge that asks for
// it before the table lists it enforces it at once.
func TestAppSentOnDemandCarriesItsAgentEntry(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	cred := &models.Credential{KeyID: "kid", Secret: "agent-key", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "agent", IsActive: true, CredentialID: cred.ID, Kind: models.AppKindAgent, AgentType: "support", MinAssurance: "jwt"}
	require.NoError(t, db.Create(app).Error)

	resp, err := server.ValidateToken(requestCtx("test"), &pb.TokenValidationRequest{Token: "agent-key", EdgeId: "edge-001", EdgeNamespace: "test"})
	require.NoError(t, err)
	require.True(t, resp.Valid, resp.ErrorMessage)
	got := resp.GetApp().GetAgent()
	require.NotNil(t, got)
	assert.EqualValues(t, app.ID, got.AppId)
	assert.Equal(t, []string{"agent", "support", "jwt", models.AgentStatusActive}, []string{got.Name, got.AgentType, got.MinAssurance, got.Status})

	assert.Nil(t, server.convertAppToProto(&models.App{Name: "ordinary"}).Agent)
}

// .318: a namespace that loses its license slot while its edge is connected
// gets a full table without the agents, once (.329: a delta without them
// would only say that they are unchanged), and an agent suspended after that
// is on the suspended list every message carries.
func TestAgentSuspendedAfterItsNamespaceLosesItsSlot(t *testing.T) {
	server, db, ent := licensedTestServerWith(t, 1)
	t.Cleanup(server.Stop)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	agent := &models.App{Name: "agent-a", Namespace: "team-a", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(agent).Error)
	stream := newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["a"] = &EdgeInstanceConnection{EdgeID: "a", Namespace: "team-a", Stream: stream, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()
	<-server.pushTokenBindings()
	require.Len(t, tokenBindingMessages(stream), 1)
	require.True(t, tokenBindingMessages(stream)[0].AgentsSet)

	ent.mu.Lock()
	delete(ent.slots, "team-a")
	ent.mu.Unlock()
	require.False(t, server.namespaceLicensed("team-a"))
	next := func() *pb.TokenBindingTable {
		t.Helper()
		before := len(tokenBindingMessages(stream))
		server.tokenBindingsChanged()
		<-server.pushTokenBindings()
		msgs := tokenBindingMessages(stream)
		require.Len(t, msgs, before+1)
		assert.False(t, msgs[before].AgentsSet)
		assert.True(t, msgs[before].AgentStatusSet)
		return msgs[before]
	}
	lost := next()
	assert.True(t, lost.Full)
	assert.Empty(t, lost.SuspendedAgentApps)

	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusSuspended))
	last := next()
	assert.False(t, last.Full)
	assert.Equal(t, []uint32{uint32(agent.ID)}, last.SuspendedAgentApps)
}
