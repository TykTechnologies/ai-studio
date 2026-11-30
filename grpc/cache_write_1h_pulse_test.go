package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protobuf "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-47 on the hub: an edge's analytics event keeps its 1 hour cache writes (never more
// than its cache writes) and its cost, so the App's budget usage moves by
// exactly that cost, and a price recalculation reprices the 1 hour writes.
func TestEdgePulse_CacheWrite1h(t *testing.T) {
	forEachPulseDB(t, func(t *testing.T, db *gorm.DB) {
		server := setupControlServer(t, db)
		t.Cleanup(server.Stop)
		const vendor, model = "bedrock", "anthropic.claude-sonnet-5"
		p := models.ModelPrice{ModelName: model, Vendor: vendor, CPT: 15e-6, CPIT: 3e-6, CacheWritePT: 3.75e-6, CacheWrite1hPT: 6e-6, Currency: "USD"}
		require.NoError(t, db.Create(&p).Error)
		app := models.App{Name: "edge app"}
		require.NoError(t, db.Create(&app).Error)

		usage := newBudgetUsageTracker()
		before, err := usage.usage(db, []models.App{app}, time.Now())
		require.NoError(t, err)

		const writes, writes1h = 10000, 6000
		cost := models.ChatRecordCostTTL(vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, 0, 100, 50, writes, writes1h, 0)
		event := func(id string, w1h uint32) *pb.AnalyticsEvent {
			return &pb.AnalyticsEvent{RequestId: id, AppId: uint32(app.ID), LlmId: 1, ModelName: model, Vendor: vendor, StatusCode: 200,
				RequestTokens: 100, ResponseTokens: 50, CacheWritePromptTokens: writes, CacheWrite_1HPromptTokens: w1h,
				TotalTokens: 100 + 50 + writes, Cost: cost, Currency: "USD", PriceMultiplier: protobuf.Float64(1), Timestamp: timestamppb.New(time.Now())}
		}
		resp, err := server.SendAnalyticsPulse(context.Background(), &pb.AnalyticsPulse{
			EdgeId: "edge-1", EdgeNamespace: "default", SequenceNumber: 1, TotalRecords: 2,
			// The second edge claims more 1 hour writes than writes.
			AnalyticsEvents: []*pb.AnalyticsEvent{event("a", writes1h), event("b", writes+5)},
		})
		require.NoError(t, err)
		require.True(t, resp.Success)

		var recs []models.LLMChatRecord
		require.Eventually(t, func() bool {
			recs = nil
			return db.Where("name = ?", model).Order("id asc").Find(&recs).Error == nil && len(recs) == 2
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, writes1h, recs[0].CacheWrite1hPromptTokens)
		assert.Equal(t, writes, recs[1].CacheWrite1hPromptTokens, "kept within the cache writes")
		assert.InDelta(t, cost, recs[0].Cost, 1e-9)

		after, err := usage.usage(db, []models.App{app}, time.Now())
		require.NoError(t, err)
		assert.InDelta(t, 2*cost, after[app.ID].cost-before[app.ID].cost, 1e-9, "the App's budget usage moves by the edge's cost")

		// A recalculation reprices the edge row's 1 hour writes at the new
		// 1 hour price (the row is at list price, multiplier 1).
		svc := &services.Service{DB: db}
		require.NoError(t, db.Model(&p).Update("cache_write_1h_pt", 8e-6).Error)
		_, err = svc.UpdateModelPriceAndRecalculate(p.ID, model, vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheReadPT, "USD")
		require.NoError(t, err)
		require.NoError(t, db.First(&recs[0], recs[0].ID).Error)
		assert.InDelta(t, models.ChatRecordCostTTL(vendor, p.CPT, p.CPIT, p.CacheWritePT, 8e-6, 0, 100, 50, writes, writes1h, 0), recs[0].Cost, 1e-9)
	})
}

// The snapshot carries a model's 1 hour cache write price, and a price
// without one leaves the field unset.
func TestSnapshot_CacheWrite1hPrice(t *testing.T) {
	server, db := setupTestServer(t, nil)
	require.NoError(t, db.Create(&models.ModelPrice{ModelName: "with-1h", Vendor: "anthropic", CPIT: 3e-6, CacheWritePT: 3.75e-6, CacheWrite1hPT: 6e-6}).Error)
	require.NoError(t, db.Create(&models.ModelPrice{ModelName: "without-1h", Vendor: "anthropic", CPIT: 3e-6, CacheWritePT: 3.75e-6}).Error)
	snap, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	got := map[string]float64{}
	for _, mp := range snap.ModelPrices {
		got[mp.ModelName] = mp.CacheWrite_1HPt
	}
	assert.Equal(t, 6e-6, got["with-1h"])
	assert.Contains(t, got, "without-1h")
	assert.Zero(t, got["without-1h"])
}
