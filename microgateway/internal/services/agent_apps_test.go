package services

import (
	"testing"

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
	t.Cleanup(func() { installAgentApps(nil) })
	db := setupToolsSyncTestDB(t)
	sync := NewEdgeSyncService(db, "")
	snap := exceptionSnapshot()
	snap.TokenIssuers = []*pb.TokenIssuerConfig{{Id: 4, Slug: "idp", Name: "IdP", Enabled: true}}
	snap.AgentApps = []*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/bot"}}},
		{AppId: 11, Status: models.AgentStatusActive},
	}
	require.NoError(t, sync.SyncConfiguration(snap))
	require.NotNil(t, InstalledAgents().Agent(10))
	assert.True(t, InstalledAgents().Agent(10).Usable())
	assert.NotNil(t, InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/bot"}))
	assert.Equal(t, uint(4), TokenIssuerID("idp"))
	assert.Zero(t, TokenIssuerID("other"))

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
