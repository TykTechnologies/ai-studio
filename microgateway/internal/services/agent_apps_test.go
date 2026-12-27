package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// znqr.12: applying a snapshot installs its agent registry; the next
// snapshot replaces it, so a suspension reaches the edge with the sync, and
// a snapshot without agents leaves none.
func TestEdgeSync_AgentApps(t *testing.T) {
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	db := setupToolsSyncTestDB(t)
	sync := NewEdgeSyncService(db, "")
	snap := exceptionSnapshot()
	snap.TokenIssuers = []*pb.TokenIssuerConfig{{Id: 4, Slug: "idp", Name: "IdP", IssuerUrl: "https://idp.example", Enabled: true}}
	snap.AgentApps = []*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/bot"}}},
		{AppId: 11, Status: models.AgentStatusActive},
	}
	require.NoError(t, sync.SyncConfiguration(snap))
	require.NotNil(t, InstalledAgents().Agent(10))
	assert.True(t, InstalledAgents().Agent(10).Usable())
	assert.NotNil(t, InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/bot"}))
	id, url := TokenIssuer("idp")
	assert.Equal(t, uint(4), id)
	assert.Equal(t, "https://idp.example", url)
	id, url = TokenIssuer("other")
	assert.Zero(t, id)
	assert.Empty(t, url)

	snap = exceptionSnapshot()
	// The hub sends a suspended agent App inactive, for edges without the
	// registry (mixed versions).
	snap.Apps[0].IsActive = false
	snap.AgentApps = []*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusSuspended},
		{AppId: 11, Status: models.AgentStatusActive},
	}
	require.NoError(t, sync.SyncConfiguration(snap))
	assert.False(t, InstalledAgents().Agent(10).Usable(), "suspended after the next sync")
	assert.True(t, InstalledAgents().Agent(11).Usable(), "other agents unaffected")
	var active bool
	require.NoError(t, db.Table("apps").Where("id = ?", 10).Select("is_active").Row().Scan(&active))
	assert.True(t, active, "stored active: this edge refuses it from the registry (agent_suspended)")
	assert.False(t, snap.Apps[0].IsActive, "the snapshot passed in is not changed")

	snap = exceptionSnapshot()
	require.NoError(t, sync.SyncConfiguration(snap))
	assert.Nil(t, InstalledAgents().Agent(10), "a snapshot without agents leaves none")
}

// TAS-124: the suspended agent list pushed with the token binding table
// overrides the snapshot's statuses (a suspension or reactivation within a
// push, not at the next snapshot) and outlives a snapshot install; without
// a list (an older control plane) the snapshot's statuses hold, and the
// last list's suspensions.
func TestAgentStatusOverlay(t *testing.T) {
	t.Cleanup(func() {
		ForgetAgents()
	})
	snapshot := []*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 1, Value: "bot"}}},
		{AppId: 11, Status: models.AgentStatusSuspended},
		{AppId: 12, Status: models.AgentStatusRevoked},
	}
	holdSnapshotAgents(snapshot)
	bot := agentregistry.Key{Kind: models.AppBindingTokenClient, IssuerID: 1, Value: "bot"}
	assert.True(t, InstalledAgents().Bound(bot).Usable())
	assert.Empty(t, AgentStatusHash())

	installAgentLists(suspendedList(10, 12))
	assert.False(t, InstalledAgents().Agent(10).Usable(), "suspended by the list")
	assert.False(t, InstalledAgents().Bound(bot).Usable(), "and so is its token client")
	assert.NotNil(t, suspendedAgentApp(10))
	assert.True(t, InstalledAgents().Agent(11).Usable(), "reactivated by the list")
	assert.Equal(t, models.AgentStatusRevoked, InstalledAgents().Agent(12).Status, "a revoked agent stays revoked")
	assert.Equal(t, models.AgentStatusActive, snapshot[0].Status, "the snapshot passed in is not changed")
	require.NotEmpty(t, AgentStatusHash())

	// The next snapshot (older than the list) keeps the list's statuses.
	installAgentApps(snapshot, time.Unix(1, 0), time.Time{})
	assert.False(t, InstalledAgents().Agent(10).Usable())
	assert.True(t, InstalledAgents().Agent(11).Usable())

	// An older control plane: the snapshot's statuses hold again, but its
	// silence reactivates nobody (v8zi).
	installAgentLists(noLists())
	assert.False(t, InstalledAgents().Agent(10).Usable())
	assert.False(t, InstalledAgents().Agent(11).Usable())
	assert.Empty(t, AgentStatusHash())
}
