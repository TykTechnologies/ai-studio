package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TAS-123: an LLM's and a datasource's identity requirements survive the
// snapshot -> SQLite -> runtime model round trip, so the edge proxy enforces
// what the hub set; a later snapshot without them clears them.
func TestEdgeSyncService_IdentityRequirements(t *testing.T) {
	db := setupToolsSyncTestDB(t)
	now := timestamppb.New(time.Now())
	reqs := &pb.IdentityRequirements{MinAssurance: "delegated", RequireSubject: "verified", MaxDelegationDepth: 2, RequiredAcr: "mfa"}
	want := models.IdentityRequirements{MinAssurance: "delegated", RequireSubject: "verified", MaxDelegationDepth: 2, RequiredACR: "mfa"}
	snapshot := func(r *pb.IdentityRequirements) *pb.ConfigurationSnapshot {
		return &pb.ConfigurationSnapshot{
			Version: "1.0.0", SnapshotTime: timestamppb.Now(),
			Llms: []*pb.LLMConfig{{Id: 1, Name: "gpt", Slug: "gpt", Vendor: "openai", Endpoint: "https://x", IsActive: true,
				ApiKeyEncrypted: "k", CreatedAt: now, UpdatedAt: now, IdentityRequirements: r}},
			Datasources: []*pb.DatasourceConfig{{Id: 30, Name: "d", IsActive: true, CreatedAt: now, UpdatedAt: now,
				IdentityRequirements: r}},
		}
	}
	sync := NewEdgeSyncService(db, "")
	require.NoError(t, sync.SyncConfiguration(snapshot(reqs)))

	var llm database.LLM
	require.NoError(t, db.First(&llm, 1).Error)
	var ds database.Datasource
	require.NoError(t, db.First(&ds, 30).Error)

	repo := database.NewRepository(db)
	adapter := NewGatewayServiceAdapter(
		NewDatabaseGatewayService(db, repo),
		NewManagementService(db, repo, &noopCryptoService{}),
		nil, &noopCryptoService{},
		NewFilterService(db, repo), NewPluginService(db, repo),
		nil, db,
	)
	active, err := adapter.GetActiveLLMs()
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, want, active[0].IdentityRequirements)
	conv := adapter.(*GatewayServiceAdapter)
	assert.Equal(t, want, conv.convertDatabaseDatasourceToModel(&ds).IdentityRequirements)

	require.NoError(t, sync.SyncConfiguration(snapshot(nil)))
	require.NoError(t, db.First(&llm, 1).Error)
	require.NoError(t, db.First(&ds, 30).Error)
	assert.Equal(t, database.IdentityRequirements{}, llm.IdentityRequirements, "cleared")
	assert.Equal(t, database.IdentityRequirements{}, ds.IdentityRequirements, "cleared")
}

func TestIdentityRequirementsFromPB(t *testing.T) {
	assert.Equal(t, database.IdentityRequirements{}, database.IdentityRequirementsFromPB(nil))
}
