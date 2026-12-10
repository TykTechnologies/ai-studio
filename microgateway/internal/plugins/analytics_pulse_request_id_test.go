package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The gateway's request id, the caller's, and whether the request produced
// usage reach the pulse, so the hub can file a blocked request's log row
// under the id its compliance event names.
func TestAnalyticsPulsePlugin_RequestIDsAndNoUsageReachPulse(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		edgeNamespace: "test",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	now := time.Now()
	_, err := plugin.HandleAnalytics(context.Background(), &interfaces.AnalyticsData{
		LLMID: 11, AppID: 408, Vendor: "openai", RequestID: "proxy_408_1", StatusCode: 400, Timestamp: now,
		GatewayRequestID: "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1b", ClientRequestID: "lb-1", NoUsage: true,
	}, nil)
	require.NoError(t, err)
	_, err = plugin.HandleAnalytics(context.Background(), &interfaces.AnalyticsData{
		LLMID: 11, AppID: 408, Vendor: "openai", RequestID: "proxy_408_2", StatusCode: 200, Timestamp: now,
		TotalTokens: 10,
	}, nil)
	require.NoError(t, err)

	pulse := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	require.Len(t, pulse.AnalyticsEvents, 2)
	blocked := pulse.AnalyticsEvents[0]
	assert.Equal(t, "proxy_408_1", blocked.RequestId)
	assert.Equal(t, "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1b", blocked.GatewayRequestId)
	assert.Equal(t, "lb-1", blocked.ClientRequestId)
	assert.True(t, blocked.NoUsage)
	assert.False(t, pulse.AnalyticsEvents[1].NoUsage)
}

// The edge's policy-block classification reaches the pulse; a record
// without one (nil) is sent without the field, as an older edge's would be.
func TestAnalyticsPulsePlugin_BlockedReachesPulse(t *testing.T) {
	plugin := &AnalyticsPulsePlugin{
		config:        &PulsePluginConfig{MaxBufferSize: 100},
		edgeID:        "test-edge",
		edgeNamespace: "test",
		lastPulseTime: time.Now().Add(-time.Minute),
	}
	now := time.Now()
	yes := true
	for _, d := range []*interfaces.AnalyticsData{
		{AppID: 408, RequestID: "blocked", StatusCode: 400, Timestamp: now, NoUsage: true, Blocked: &yes, BlockType: "filter_block"},
		{AppID: 408, RequestID: "unknown", StatusCode: 400, Timestamp: now, NoUsage: true},
	} {
		_, err := plugin.HandleAnalytics(context.Background(), d, nil)
		require.NoError(t, err)
	}
	pulse := plugin.buildPulseMessage(plugin.analyticsBuffer, plugin.analyticsMetadata, nil, nil, nil, nil, 1)
	require.Len(t, pulse.AnalyticsEvents, 2)
	require.NotNil(t, pulse.AnalyticsEvents[0].Blocked)
	assert.True(t, pulse.AnalyticsEvents[0].GetBlocked())
	assert.Equal(t, "filter_block", pulse.AnalyticsEvents[0].BlockType)
	assert.Nil(t, pulse.AnalyticsEvents[1].Blocked)
}

// The flag rides with the buffered record through a failed pulse: the batch
// put back and sent again carries it, bodies or not, so the hub never sees a
// blocked request as unknown (NULL) because a pulse failed. The edge keeps
// pulse records in memory only (see the outage test); a restart loses the
// record whole, flag and all, rather than sending it without the flag.
func TestAnalyticsPulsePlugin_BlockedSurvivesAFailedPulse(t *testing.T) {
	hub := &fakeSyncClient{failures: 1 << 30}
	p := newRetryPlugin(hub, PulsePluginConfig{MaxRetries: 1})
	yes, no := true, false
	now := time.Now()
	for _, d := range []*interfaces.AnalyticsData{
		{AppID: 9, RequestID: "blocked", StatusCode: 400, Timestamp: now, NoUsage: true, Blocked: &yes, BlockType: "filter_block"},
		{AppID: 9, RequestID: "allowed", StatusCode: 400, Timestamp: now, NoUsage: true, Blocked: &no},
	} {
		_, err := p.HandleAnalytics(context.Background(), d, nil)
		require.NoError(t, err)
	}

	p.sendPulse() // the hub is down: given up after its retries, the batch goes back
	require.Equal(t, 2, p.totalBufferedLocked())
	hub.mu.Lock()
	hub.failures = 0
	hub.mu.Unlock()
	p.sendPulse()

	hub.mu.Lock()
	defer hub.mu.Unlock()
	require.NotEmpty(t, hub.pulses)
	delivered := hub.pulses[len(hub.pulses)-1] // the fake records failed attempts too
	require.Len(t, delivered.AnalyticsEvents, 2)
	got := map[string]*bool{}
	types := map[string]string{}
	for _, ev := range delivered.AnalyticsEvents {
		got[ev.RequestId], types[ev.RequestId] = ev.Blocked, ev.BlockType
		assert.Empty(t, ev.ResponseBody, "bodies are not sent (include_request_response_data off)")
	}
	require.NotNil(t, got["blocked"])
	assert.True(t, *got["blocked"])
	assert.Equal(t, "filter_block", types["blocked"])
	require.NotNil(t, got["allowed"])
	assert.False(t, *got["allowed"])
}
