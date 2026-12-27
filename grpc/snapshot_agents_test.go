package grpc

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// znqr.12: the snapshot carries each agent App with its status and approved
// bindings, in a section that counts in the checksum (Apps do not); a
// namespace without agents has no section, so its checksum is unchanged.
func TestSnapshot_AgentApps(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")
	createTestApps(db, "", llms)
	bindingIssuer(t, db)
	snapshot := func() *pb.ConfigurationSnapshot {
		snap, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		return snap
	}

	none := snapshot()
	assert.Nil(t, none.AgentApps, "no agent Apps: no section")
	without, err := ComputeSnapshotChecksum(none)
	require.NoError(t, err)
	none.AgentApps = []*pb.AgentAppConfig{}
	withEmpty, err := ComputeSnapshotChecksum(none)
	require.NoError(t, err)
	assert.Equal(t, without, withEmpty, "an empty section leaves the checksum as before agents existed")

	agent := &models.App{Name: "bot", IsActive: true, Kind: models.AppKindAgent, AgentType: "support", MinAssurance: "jwt",
		MayAssertSubject: true, AssertSubjectPattern: "*@acme.com"}
	require.NoError(t, agent.Create(db))
	// Inactive Apps are not in the snapshot, agents included.
	other := &models.App{Name: "off", Kind: models.AppKindAgent}
	require.NoError(t, other.Create(db))
	require.NoError(t, db.Model(other).Update("is_active", false).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/bot", ApprovalStatus: models.TokenBindingApproved}).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, TenantID: "t1", ClientID: "c1", ApprovalStatus: models.TokenBindingApproved}).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenSubject, IssuerID: 1, ClientID: "pending-sub", ApprovalStatus: models.TokenBindingPending}).Error)

	withAgent := snapshot()
	require.Len(t, withAgent.AgentApps, 1)
	got := withAgent.AgentApps[0]
	assert.Equal(t, uint32(agent.ID), got.AppId)
	assert.Equal(t, "support", got.AgentType)
	assert.Equal(t, "bot", got.Name, "the App name, for tyk.identity.agent.name")
	assert.Equal(t, models.AgentStatusActive, got.Status)
	assert.Equal(t, "jwt", got.MinAssurance)
	assert.True(t, got.MayAssertSubject)
	assert.Equal(t, "*@acme.com", got.AssertSubjectPattern)
	// The token binding stream reads the Apps itself.
	streamed, err := namespaceAgentApps(db, "default")
	require.NoError(t, err)
	require.NotEmpty(t, streamed)
	assert.True(t, streamed[0].MayAssertSubject)
	assert.Equal(t, "*@acme.com", streamed[0].AssertSubjectPattern)
	require.Len(t, got.Bindings, 2, "a pending binding stays on the hub")
	assert.Equal(t, &pb.AgentBindingConfig{Kind: models.AppBindingSPIFFE, Value: "spiffe://example.org/bot"}, got.Bindings[0])
	assert.Equal(t, &pb.AgentBindingConfig{Kind: models.AppBindingTokenClient, IssuerId: 1, TenantId: "t1", Value: "c1"}, got.Bindings[1])
	assert.NotEqual(t, none.Checksum, withAgent.Checksum, "a new agent marks edges pending")
	assert.Equal(t, withAgent.Checksum, snapshot().Checksum, "stable")

	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusSuspended))
	suspended := snapshot()
	require.Len(t, suspended.AgentApps, 1, "a suspended agent stays listed, so edges refuse it")
	assert.Equal(t, models.AgentStatusSuspended, suspended.AgentApps[0].Status)
	assert.NotEqual(t, withAgent.Checksum, suspended.Checksum, "suspending marks edges pending")
	// Mixed versions: an edge without the registry sees the suspended agent
	// App inactive, in the snapshot and in credential sync / pull-on-miss.
	appActive := func(snap *pb.ConfigurationSnapshot, id uint) bool {
		for _, a := range snap.Apps {
			if a.Id == uint32(id) {
				return a.IsActive
			}
		}
		t.Fatalf("app %d not in the snapshot", id)
		return false
	}
	assert.True(t, appActive(withAgent, agent.ID))
	assert.False(t, appActive(suspended, agent.ID), "a pre-agent edge refuses it as an inactive App")
	var stored models.App
	require.NoError(t, db.First(&stored, agent.ID).Error)
	assert.True(t, stored.IsActive, "the hub's App itself stays active")
	assert.False(t, server.AppConfig(&stored).IsActive, "credential sync and pull-on-miss send it inactive too")
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusRevoked))
	require.NoError(t, db.First(&stored, agent.ID).Error)
	assert.False(t, server.AppConfig(&stored).IsActive, "revoked")
	require.NoError(t, db.Model(&stored).UpdateColumn("agent_status", models.AgentStatusActive).Error)
	require.NoError(t, db.First(&stored, agent.ID).Error)
	assert.True(t, server.AppConfig(&stored).IsActive)
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusActive))
	assert.Equal(t, withAgent.Checksum, snapshot().Checksum, "reactivating restores it")

	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingKey, ClientID: "77", ApprovalStatus: models.TokenBindingApproved}).Error)
	assert.NotEqual(t, withAgent.Checksum, snapshot().Checksum, "a new binding marks edges pending")
}

// znqr.12: the token binding table leaves out a suspended or revoked agent
// App's client, as it does an inactive App's.
func TestLiveTokenBindingsMarkSuspendedAgentsOff(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	agent := &models.App{Name: "bot", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, agent.Create(db))
	plain := &models.App{Name: "plain", IsActive: true}
	require.NoError(t, plain.Create(db))
	require.NoError(t, agent.ActivateCredential(db))
	require.NoError(t, plain.ActivateCredential(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, ClientID: "agent", ApprovalStatus: models.TokenBindingApproved}).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: plain.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, ClientID: "plain", ApprovalStatus: models.TokenBindingApproved}).Error)
	clients := func() []string {
		table, err := liveTokenBindings(db, models.DefaultNamespace)
		require.NoError(t, err)
		var out []string
		require.Len(t, table, 2, "a client whose App is off stays in the table")
		for k, b := range table {
			if !b.Off {
				out = append(out, k.ClientID)
			}
		}
		return out
	}

	assert.ElementsMatch(t, []string{"agent", "plain"}, clients())
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusSuspended))
	assert.Equal(t, []string{"plain"}, clients(), "suspended")
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusActive))
	assert.ElementsMatch(t, []string{"agent", "plain"}, clients(), "reactivated")
	require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusRevoked))
	assert.Equal(t, []string{"plain"}, clients(), "revoked")
}

// The hub has an Entra agent in a namespace exactly when the registry that the
// namespace's edges get has it.
func TestBoundEntraAgent_AsTheRegistry(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	for i, app := range []models.App{
		{Name: "global", Kind: models.AppKindAgent, IsActive: true},
		{Name: "local", Kind: models.AppKindAgent, IsActive: true, Namespace: "default"},
		{Name: "eu", Kind: models.AppKindAgent, IsActive: true, Namespace: "eu"},
		{Name: "off", Kind: models.AppKindAgent},
		{Name: "suspended", Kind: models.AppKindAgent, IsActive: true, AgentStatus: models.AgentStatusSuspended},
		{Name: "ordinary", IsActive: true},
		{Name: "pending", Kind: models.AppKindAgent, IsActive: true},
		{Name: "deleted", Kind: models.AppKindAgent, IsActive: true},
	} {
		status := models.TokenBindingApproved
		if app.Name == "pending" {
			status = models.TokenBindingPending
		}
		require.NoError(t, db.Create(&app).Error)
		// Create stores an inactive App as active, the column's default.
		require.NoError(t, db.Model(&app).Update("is_active", app.Name != "off").Error)
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingEntraAgent, IssuerID: 1, TenantID: fmt.Sprint("t", i%2), ClientID: app.Name, ApprovalStatus: status}).Error)
		if app.Name == "deleted" {
			require.NoError(t, db.Delete(&app).Error)
		}
	}
	for namespace, want := range map[string][]string{"default": {"global", "local", "off", "suspended"}, "eu": {"global", "eu", "off", "suspended"}, "us": {"global", "off", "suspended"}} {
		cfgs, err := namespaceAgentApps(db, namespace)
		require.NoError(t, err)
		registry := agentregistry.New(cfgs)
		var got []string
		for _, client := range []string{"global", "local", "eu", "off", "suspended", "ordinary", "pending", "deleted", "nobody"} {
			bound, err := boundEntraAgent(db, namespace, 1, client)
			require.NoError(t, err)
			assert.Equal(t, registry.EntraAgent(1, client) != nil, bound, "%s: %s", namespace, client)
			if bound {
				got = append(got, client)
			}
			elsewhere, err := boundEntraAgent(db, namespace, 2, client)
			require.NoError(t, err)
			assert.False(t, elsewhere, "another issuer")
		}
		assert.Equal(t, want, got, namespace)
	}
	// Every name of the default namespace.
	for _, namespace := range []string{"", "global", "default"} {
		for client, want := range map[string]bool{"global": true, "local": true, "eu": false} {
			got, err := unprovenAgent(db, namespace, &tokenauth.Result{IssuerID: 1, UnprovenAgent: &tokenauth.UnprovenAgent{ClientID: client}})
			require.NoError(t, err)
			assert.Equal(t, want, got, "%q: %s", namespace, client)
		}
	}
}
