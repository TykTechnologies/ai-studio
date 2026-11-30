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

// TAS-35: a hub LLM's selectable models survive the snapshot -> SQLite ->
// runtime LLM round trip, so the edge's Anthropic bridge resolves the
// client's model as the hub does. A later snapshot without them clears them.
func TestEdgeSyncService_SelectableModelsRoundTrip(t *testing.T) {
	db := setupToolsSyncTestDB(t)
	now := timestamppb.New(time.Now())
	const ids = `["us.anthropic.claude-haiku-4-5-20251001-v1:0","global.anthropic.claude-sonnet-4-5-20250929-v1:0"]`
	snapshot := func(selectable string) *pb.ConfigurationSnapshot {
		return &pb.ConfigurationSnapshot{
			Version: "1.0.0", SnapshotTime: timestamppb.Now(),
			Llms: []*pb.LLMConfig{
				{Id: 1, Name: "claude", Slug: "claude", Vendor: "bedrock", Endpoint: "us-east-1", IsActive: true,
					DefaultModel: "global.anthropic.claude-sonnet-4-5-20250929-v1:0", ApiKeyEncrypted: "k",
					CreatedAt: now, UpdatedAt: now, SelectableModels: selectable},
				{Id: 2, Name: "plain", Slug: "plain", Vendor: "bedrock", Endpoint: "us-east-1", IsActive: true,
					ApiKeyEncrypted: "k", CreatedAt: now, UpdatedAt: now},
			},
		}
	}
	runtime := func() map[string]models.LLM {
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
		by := map[string]models.LLM{}
		for _, l := range active {
			by[l.Name] = l
		}
		return by
	}

	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot(ids)))
	var stored, plain database.LLM
	require.NoError(t, db.First(&stored, 1).Error)
	assert.JSONEq(t, ids, string(stored.SelectableModels))
	require.NoError(t, db.First(&plain, 2).Error)
	assert.Empty(t, plain.SelectableModels, "none stays NULL")

	by := runtime()
	assert.Equal(t, []string{"us.anthropic.claude-haiku-4-5-20251001-v1:0", "global.anthropic.claude-sonnet-4-5-20250929-v1:0"},
		by["claude"].SelectableModels, "the proxy's LLM carries the list")
	assert.Nil(t, by["plain"].SelectableModels)
	assert.Equal(t, []string{"us.anthropic.claude-haiku-4-5-20251001-v1:0", "global.anthropic.claude-sonnet-4-5-20250929-v1:0"},
		ConvertToMidsommarLLM(stored).SelectableModels)

	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot("")))
	var cleared database.LLM
	require.NoError(t, db.First(&cleared, 1).Error)
	assert.Empty(t, cleared.SelectableModels, "cleared on the hub, cleared on the edge")
	assert.Nil(t, runtime()["claude"].SelectableModels)
}
