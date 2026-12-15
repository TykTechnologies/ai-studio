package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The hub's vendor end-user switch survives the snapshot -> SQLite ->
// runtime model round trip, and a later snapshot without it clears it.
func TestEdgeSyncService_VendorEndUserID(t *testing.T) {
	db := setupToolsSyncTestDB(t)
	now := timestamppb.New(time.Now())
	snapshot := &pb.ConfigurationSnapshot{
		Version:      "1.0.0",
		SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{
			{Id: 1, Name: "on", Slug: "on", Vendor: "openai", Endpoint: "https://x", IsActive: true,
				ApiKeyEncrypted: "k", CreatedAt: now, UpdatedAt: now, VendorEndUserId: true},
			{Id: 2, Name: "off", Slug: "off", Vendor: "anthropic", Endpoint: "https://y", IsActive: true,
				ApiKeyEncrypted: "k", CreatedAt: now, UpdatedAt: now},
		},
	}
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot))

	var llm database.LLM
	require.NoError(t, db.First(&llm, 1).Error)
	assert.True(t, llm.VendorEndUserID)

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
	got := map[string]bool{}
	for _, l := range active {
		got[l.Name] = l.VendorEndUserID
	}
	assert.Equal(t, map[string]bool{"on": true, "off": false}, got, "off by default")

	snapshot.Llms[0].VendorEndUserId = false
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
	require.NoError(t, db.First(&llm, 1).Error)
	assert.False(t, llm.VendorEndUserID)
}
