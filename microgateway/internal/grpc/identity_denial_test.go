package grpc

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-119 (znqr.18): a refusal report goes to the hub on the control stream,
// never on the edge's event bus; without a stream it is an error.
func TestSendIdentityDenial(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1", EdgeNamespace: "ns"}}, "test", "h", "t")
	var mu sync.Mutex
	onBus := 0
	c.GetEventBus().SubscribeAll(func(eventbridge.Event) { mu.Lock(); onBus++; mu.Unlock() })
	d := identityaudit.Denial{Code: "delegation_depth_exceeded", AppID: 7, Suppressed: 3}
	require.Error(t, c.SendIdentityDenial(d))

	stream := &recordingStream{}
	c.setStream(stream)
	require.NoError(t, c.SendIdentityDenial(d))
	require.Len(t, stream.events(), 1)
	frame := stream.events()[0]
	assert.Equal(t, eventbridge.IdentityDenialTopic, frame.Topic)
	assert.Equal(t, "edge-1", frame.Origin)
	assert.Equal(t, int32(eventbridge.DirUp), frame.Dir)
	var got identityaudit.Denial
	require.NoError(t, json.Unmarshal(frame.Payload, &got))
	assert.Equal(t, d, got)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, onBus)
}
