//go:build !enterprise

// The Studio control server needs the Enterprise registrations in an
// enterprise build, which this module's test binary does not link; the CE
// build covers the hand-off, which is the same in both.

package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	studiogrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-47 end to end: a 1 hour cache write price set on the hub reaches the
// edge in the configuration snapshot and prices the edge's usage, and the
// edge's chat record reaches the hub through the analytics handler and the
// analytics pulse with its 1 hour cache writes and its cost. Edge and hub
// both on SQLite, and both on Postgres (MGW_TEST_POSTGRES_DSN, DATABASE_URL).
func TestCacheWrite1h_HubPriceToEdgeAndEdgeUsageToHub(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			hub := hubDB(t, kind)
			var edge *gorm.DB
			if kind == "sqlite" {
				edge, _, _ = setupManagementTestDB(t)
			} else {
				edge = openPostgresSchema(t)
			}

			analytics.ResetHandler()
			ctx, cancel := context.WithCancel(context.Background())
			analytics.InitDefault(ctx, hub)
			t.Cleanup(func() { cancel(); analytics.ResetHandler() })
			server, err := studiogrpc.NewControlServer(&studiogrpc.Config{GRPCHost: "localhost", AuthToken: "t", EncryptionKey: "12345678901234567890123456789012"}, hub)
			require.NoError(t, err)
			t.Cleanup(server.Stop)

			// The hub's price, with a 1 hour cache write price.
			const vendor, model = "anthropic", "claude-sonnet-5"
			hubPrice := models.ModelPrice{ModelName: model, Vendor: vendor, CPT: 15e-6, CPIT: 3e-6,
				CacheWritePT: 3.75e-6, CacheWrite1hPT: 6e-6, CacheReadPT: 0.3e-6, Currency: "USD"}
			require.NoError(t, hub.Create(&hubPrice).Error)
			// The edge's analytics rows reference an LLM it has synced.
			llm := models.LLM{Name: "Claude", Vendor: models.ANTHROPIC, Active: true, APIKey: "sk-ant-test", DefaultModel: model}
			require.NoError(t, hub.Create(&llm).Error)

			// A push: the edge applies the hub's snapshot.
			snap, err := server.GetFullConfiguration(studiogrpc.EdgeContext(context.Background(), "default"), &pb.ConfigurationRequest{})
			require.NoError(t, err)
			require.NoError(t, NewEdgeSyncService(edge, "").SyncConfiguration(snap))
			var stored database.ModelPrice
			require.NoError(t, edge.Where("model_name = ? AND vendor = ?", model, vendor).First(&stored).Error)
			assert.Equal(t, 6e-6, stored.CacheWrite1hPT, "the 1 hour price reaches the edge")

			// The App as the edge synced it from the hub: the hub keeps pulse
			// records only for its own global or same-namespace Apps.
			edgeApp := &database.App{Name: "edge app", IsActive: true}
			edgeApp.ID = hubApp(t, hub)
			require.NoError(t, edge.Create(edgeApp).Error)

			// The edge's proxy prices its usage from the adapter's price.
			repo := database.NewRepository(edge)
			adapter := NewGatewayServiceAdapter(NewDatabaseGatewayService(edge, repo),
				NewManagementService(edge, repo, &noopCryptoService{}), nil, &noopCryptoService{},
				NewFilterService(edge, repo), NewPluginService(edge, repo), nil, edge)
			price, err := adapter.GetModelPriceByModelNameAndVendor(model, vendor)
			require.NoError(t, err)
			require.Equal(t, 6e-6, price.CacheWrite1hPT)
			const prompt, response, writes, writes1h, reads = 100, 50, 10000, 6000, 2000
			cost := models.ChatRecordCostTTL(vendor, price.CPT, price.CPIT, price.CacheWritePT, price.CacheWrite1hPT, price.CacheReadPT,
				prompt, response, writes, writes1h, reads)
			assert.InDelta(t, (response*15e-6+prompt*3e-6+(writes-writes1h)*3.75e-6+writes1h*6e-6+reads*0.3e-6)*10000, cost, 1e-9)

			pm := plugins.NewPluginManager(nil)
			pm.SetEdgeClient(hubEdgeClient{hubPulseClient{hub: server}})
			require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
				Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
				Config: map[string]interface{}{"interval_seconds": 1},
			}}))
			t.Cleanup(func() { pm.Shutdown(context.Background()) })
			handler := NewMicrogatewaAnalyticsHandler(edge, &config.AnalyticsConfig{Enabled: true, BufferSize: 10, FlushInterval: time.Second}, pm, nil)
			t.Cleanup(handler.Stop)
			handler.RecordChatRecord(context.Background(), &models.LLMChatRecord{
				LLMID: llm.ID, AppID: edgeApp.ID, Name: model, Vendor: vendor,
				PromptTokens: prompt, ResponseTokens: response, CacheWritePromptTokens: writes, CacheWrite1hPromptTokens: writes1h,
				CacheReadPromptTokens: reads, TotalTokens: prompt + response + writes + reads, Cost: cost, Currency: "USD", TimeStamp: time.Now(),
			})

			var rec models.LLMChatRecord
			require.Eventually(t, func() bool {
				return hub.Where("name = ?", model).First(&rec).Error == nil
			}, 15*time.Second, 50*time.Millisecond, "the edge's row reaches the hub")
			assert.Equal(t, writes, rec.CacheWritePromptTokens)
			assert.Equal(t, writes1h, rec.CacheWrite1hPromptTokens, "the 1 hour writes reach the hub")
			assert.InDelta(t, cost, rec.Cost, 1e-9, "the edge's cost is the hub's")

			var events []database.AnalyticsEvent
			require.Eventually(t, func() bool {
				events = nil
				return edge.Find(&events).Error == nil && len(events) == 1
			}, 15*time.Second, 50*time.Millisecond, "the edge writes its own analytics row")
			assert.Equal(t, writes1h, events[0].CacheWrite1hPromptTokens, "the edge's own analytics row keeps them")
		})
	}
}
