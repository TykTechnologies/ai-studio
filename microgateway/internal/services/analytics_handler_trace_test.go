package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// pulseHub keeps the events of the pulses it gets.
type pulseHub struct {
	pb.ConfigurationSyncServiceClient
	events []*pb.AnalyticsEvent
}

func (h *pulseHub) SendAnalyticsPulse(_ context.Context, p *pb.AnalyticsPulse, _ ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	h.events = append(h.events, p.AnalyticsEvents...)
	return &pb.AnalyticsPulseResponse{Success: true, ProcessedRecords: uint64(p.TotalRecords)}, nil
}

func (h *pulseHub) GetGRPCClient() pb.ConfigurationSyncServiceClient { return h }
func (h *pulseHub) GetEdgeID() string                                { return "edge" }
func (h *pulseHub) GetEdgeNamespace() string                         { return "" }

// A call's trace and step reach the hub, also when the call has no usage (it
// was blocked, or failed).
func TestRecordExchange_PulseCarriesTheTrace(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, database.Migrate(db))
	hub := &pulseHub{}
	pm := plugins.NewPluginManager(nil)
	pm.SetEdgeClient(hub)
	require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
	}}))
	handler := NewMicrogatewaAnalyticsHandler(db, nil, pm, nil)

	const trace, used, blocked = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", "00f067aa0ba902b8"
	now := time.Now()
	handler.RecordExchange(t.Context(), &models.ProxyLog{AppID: 1, LLMID: 2, ResponseCode: 200, TimeStamp: now, TraceSpanID: used, TraceID: trace},
		&models.LLMChatRecord{AppID: 1, LLMID: 2, TimeStamp: now})
	handler.RecordExchange(t.Context(), &models.ProxyLog{AppID: 1, LLMID: 2, ResponseCode: 403, TimeStamp: now, TraceSpanID: blocked, TraceID: trace}, nil)
	require.NoError(t, pm.Shutdown(context.Background()))

	require.Len(t, hub.events, 2)
	for i, span := range []string{used, blocked} {
		assert.Equal(t, i == 1, hub.events[i].NoUsage)
		assert.Equal(t, span, hub.events[i].TraceSpanId)
		assert.Equal(t, trace, hub.events[i].TraceId)
	}
}
