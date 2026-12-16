package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// TAS-135 LP4: a request's performance record reaches the pulse event, and
// survives the wire with "measured 0" distinct from "not measured". A
// request without one (no timing recorded) sends no field, so the hub stores
// NULL.
func TestAnalyticsPulsePlugin_PerformanceReachesPulse(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	i64 := func(v int64) *int64 { return &v }
	yes, no := true, false
	model, router := "gpt-4o-mini", uint(9)
	perf := &interfaces.RequestPerformance{Streaming: &yes, TTFTMS: i64(120), FirstAnswerMS: i64(150), ProviderTTFTMS: i64(100),
		ProviderMS: i64(800), GenerationMS: i64(690), OverheadAuthMS: i64(3), OverheadFiltersMS: i64(0),
		OverheadResponseMS: i64(5), AttemptRequestedModel: &model, GatewayRefused: &no, RouterID: &router}
	for _, d := range []*interfaces.AnalyticsData{
		{LLMID: 7, AppID: 5, ModelName: "gpt-4o", Vendor: "openai", RequestID: "req-1", StatusCode: 200, Timestamp: time.Now(), Performance: perf},
		{LLMID: 7, AppID: 5, ModelName: "gpt-4o", Vendor: "openai", RequestID: "req-2", StatusCode: 200, Timestamp: time.Now()},
	} {
		_, err := plugin.HandleAnalytics(context.Background(), d, nil)
		require.NoError(t, err)
	}
	built := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	wire, err := proto.Marshal(built)
	require.NoError(t, err)
	var pulse pb.AnalyticsPulse
	require.NoError(t, proto.Unmarshal(wire, &pulse))
	require.Len(t, pulse.AnalyticsEvents, 2)

	e := pulse.AnalyticsEvents[0]
	assert.True(t, e.GetStreaming())
	assert.Equal(t, int64(120), e.GetTtftMs())
	assert.Equal(t, int64(150), e.GetFirstAnswerMs())
	assert.Equal(t, int64(100), e.GetProviderTtftMs())
	assert.Equal(t, int64(800), e.GetProviderMs())
	assert.Equal(t, int64(690), e.GetGenerationMs())
	assert.Equal(t, int64(3), e.GetOverheadAuthMs())
	require.NotNil(t, e.OverheadFiltersMs, "a measured 0 is sent")
	assert.Equal(t, int64(0), *e.OverheadFiltersMs)
	assert.Nil(t, e.OverheadTranslateMs, "not measured: not sent")
	assert.Equal(t, int64(5), e.GetOverheadResponseMs())
	assert.Equal(t, "gpt-4o-mini", e.GetAttemptRequestedModel())
	require.NotNil(t, e.GatewayRefused)
	assert.False(t, *e.GatewayRefused)
	assert.Equal(t, uint32(9), e.GetRouterId())

	e = pulse.AnalyticsEvents[1]
	for name, v := range map[string]bool{"streaming": e.Streaming != nil, "ttft": e.TtftMs != nil, "provider": e.ProviderMs != nil,
		"auth": e.OverheadAuthMs != nil, "model": e.AttemptRequestedModel != nil, "refused": e.GatewayRefused != nil, "router": e.RouterId != nil} {
		assert.False(t, v, "no performance record: %s not sent", name)
	}
}
