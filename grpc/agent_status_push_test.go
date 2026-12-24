package grpc

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"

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
	assert.Equal(t, tokenbinding.Table{}.Hash(), server.heartbeatTokenState("team-b").hash, "unlicensed: still the empty table")
	assert.Equal(t, tokenbinding.AgentStatusHash(want), server.heartbeatTokenState("team-b").agentHash, "unlicensed: the real list's hash")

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

// TAS-84 znqr.428: an agent App whose credential or owner is switched off is
// listed as suspended on the binding stream, so its SPIFFE ID and its other
// identities are refused as its key is, and is served again when it is
// switched back on. The creator of an App its project owns does not count.
func TestSwitchedOffAgentAppsAreListedAsSuspended(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	owner := &models.User{Email: "owner@example.test", Name: "Owner"}
	require.NoError(t, db.Create(owner).Error)
	agent := func(name string) *models.App {
		a := &models.App{Name: name, IsActive: true, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive, UserID: owner.ID}
		require.NoError(t, a.Create(db))
		require.NoError(t, a.ActivateCredential(db))
		return a
	}
	bot, projectBot := agent("bot"), agent("project-bot")
	require.NoError(t, db.Model(projectBot).UpdateColumn("owner_type", models.AppOwnerProject).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: bot.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.test/bot", ApprovalStatus: models.TokenBindingApproved}).Error)

	suspended := func() []uint32 {
		t.Helper()
		server.tokenBindingsChanged()
		e, err := server.readTokenState(models.DefaultNamespace)
		require.NoError(t, err)
		require.Len(t, e.agentCfgs, 2)
		for _, c := range e.agentCfgs {
			assert.Equal(t, c.Status != models.AgentStatusActive, len(e.agents) > 0 && e.agents[0] == c.AppId, "the registry and the list agree")
		}
		require.Len(t, e.agentCfgs[0].Bindings, 1, "its identities stay, so the edge refuses it by them")
		return e.agents
	}
	off := []uint32{uint32(bot.ID)}
	assert.Empty(t, suspended())

	require.NoError(t, bot.DeactivateCredential(db))
	assert.Equal(t, off, suspended(), "credential off")
	require.NoError(t, bot.ActivateCredential(db))
	assert.Empty(t, suspended(), "credential on again")

	require.NoError(t, models.SetDisabled(db, owner.ID, true))
	assert.Equal(t, off, suspended(), "owner disabled; the project's App keeps running")
	require.NoError(t, models.SetDisabled(db, owner.ID, false))
	assert.Empty(t, suspended(), "owner enabled again")
}

// A large customer's links fit a message: 10,000 users, a third of them
// disabled, each with a long subject.
func TestTokenUserLinksSizeWithDisabledUsers(t *testing.T) {
	const users = 10000
	size := func(disabled int) int {
		links := make([]*pb.TokenUserLink, 0, users)
		for i := range users {
			l := &pb.TokenUserLink{IssuerId: 1, IssuerKey: "https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0|sub|entra",
				Subject: fmt.Sprintf("%064d", i), UserId: uint32(i + 1)}
			if i < disabled {
				l.Disabled = true
			} else {
				l.DefaultProjectId, l.HasMemberApp = 100000, true
				l.Entitlements = &pb.UserEntitlements{Unrestricted: true}
			}
			links = append(links, l)
		}
		return proto.Size(&pb.TokenBindingTable{Full: true, UserLinksSet: true, UserLinks: links})
	}
	none, third, all := size(0), size(users/3), size(users)
	t.Logf("%d users: %d bytes with none disabled, %d with a third, %d with all", users, none, third, all)
	assert.LessOrEqual(t, third, none, "a disabled user's link is no larger than an enabled one's")
	assert.LessOrEqual(t, all, third)
	assert.Less(t, none, defaultMaxMessageSize/4, "with room for the table and the agents")
}
