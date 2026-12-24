package grpc

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// events returns the event frames sent.
func (s *recordingStream) events() []*pb.EventFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*pb.EventFrame
	for _, m := range s.sent {
		if e := m.GetEvent(); e != nil {
			out = append(out, e)
		}
	}
	return out
}

// TAS-84 znqr.198: a provision request carries the user's token, so it goes
// to the hub on the control stream and never on the edge's event bus, where
// gateway plugins subscribe (SubscribeAll included).
func TestRequestUserProvision_NeverOnTheEdgeBus(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1", EdgeNamespace: "ns"}}, "test", "h", "t")
	stream := &recordingStream{}
	c.setStream(stream)
	c.setupEventBridge() // the bridge forwards DirUp bus events to the stream, as in production
	t.Cleanup(c.stopEventBridge)

	const token = "eyJhbGciOiJSUzI1NiJ9.live-user-token.sig"
	var mu sync.Mutex
	var seen []eventbridge.Event
	c.GetEventBus().SubscribeAll(func(ev eventbridge.Event) {
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	})
	c.GetEventBus().Subscribe(tokenauth.UserProvisionTopic, func(ev eventbridge.Event) {
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	})

	c.RequestUserProvision(tokenauth.UserProvisionRequest{IssuerID: 3, Token: token})

	// The hub gets it: one frame on the stream, with the token.
	require.Eventually(t, func() bool { return len(stream.events()) == 1 }, 2*time.Second, 5*time.Millisecond)
	frame := stream.events()[0]
	assert.Equal(t, tokenauth.UserProvisionTopic, frame.Topic)
	assert.Equal(t, "edge-1", frame.Origin)
	assert.Equal(t, int32(eventbridge.DirUp), frame.Dir)
	var req tokenauth.UserProvisionRequest
	require.NoError(t, json.Unmarshal(frame.Payload, &req))
	assert.Equal(t, tokenauth.UserProvisionRequest{IssuerID: 3, Token: token}, req)

	// The bus never saw it: a sentinel published after it reaches the
	// subscriber alone.
	c.GetEventBus().Publish(eventbridge.Event{ID: "sentinel", Topic: "test.sentinel", Dir: eventbridge.DirLocal})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range seen {
			if ev.ID == "sentinel" {
				return true
			}
		}
		return false
	}, 2*time.Second, 5*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for _, ev := range seen {
		assert.NotEqual(t, tokenauth.UserProvisionTopic, ev.Topic, "a provision request on the edge bus")
		assert.False(t, strings.Contains(string(ev.Payload), token), "the token on the edge bus (%s)", ev.Topic)
	}
	assert.Len(t, seen, 1, "the sentinel only")
}

// Without a stream the request is dropped, not queued on the bus.
func TestRequestUserProvision_NoStreamDrops(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	var mu sync.Mutex
	n := 0
	c.GetEventBus().SubscribeAll(func(eventbridge.Event) { mu.Lock(); n++; mu.Unlock() })
	c.RequestUserProvision(tokenauth.UserProvisionRequest{IssuerID: 1, Token: "t"})
	require.Eventually(t, func() bool { return len(c.userProvisionSends) == 0 }, 2*time.Second, 5*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, n)
}
