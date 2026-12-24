package grpc

import (
	"encoding/json"
	"errors"
	"strings"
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
	d := identityaudit.Denial{Code: "delegation_depth_exceeded", AppID: 7, Suppressed: 3,
		ActorID: "bot", ActorVerification: "declared", SubjectID: "alice", SubjectVerification: "asserted"}
	require.Error(t, c.SendIdentityDenial(d))

	stream := &recordingStream{}
	c.setStream(stream)
	require.Error(t, c.SendIdentityDenial(d), "not registered on the stream yet")
	require.Empty(t, stream.events())
	c.connected.Store(true)
	require.NoError(t, c.SendIdentityDenial(d))
	require.Len(t, stream.events(), 1)
	frame := stream.events()[0]
	assert.Equal(t, eventbridge.IdentityDenialTopic, frame.Topic)
	assert.Equal(t, "edge-1", frame.Origin)
	assert.Equal(t, int32(eventbridge.DirUp), frame.Dir)
	var got identityaudit.Denial
	require.NoError(t, json.Unmarshal(frame.Payload, &got))
	assert.Equal(t, d, got)

	// Overlong texts are cut: the control plane refuses a large report.
	d.SubjectID, d.Detail = strings.Repeat("s", 1<<20), strings.Repeat("d", 1<<20)
	require.NoError(t, c.SendIdentityDenial(d))
	require.Len(t, stream.events(), 2)
	assert.Less(t, len(stream.events()[1].Payload), 2048)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, onBus)
}

// An answered heartbeat confirms the reports sent before it, and no later
// ones; what is not confirmed when the stream ends may be lost.
func TestDenialReports(t *testing.T) {
	var r denialReports
	report := func() { require.NoError(t, r.send(func() error { return nil })) }

	assert.Zero(t, r.streamEnded(), "nothing sent")

	report()
	report()
	r.heartbeatSent()
	report()
	r.heartbeatSent()
	report()
	r.heartbeatAnswered()
	assert.Equal(t, 2, r.streamEnded(), "one before the unanswered heartbeat, one after it")

	// The next stream starts over: an answer covers its own reports only.
	report()
	r.heartbeatAnswered()
	assert.Equal(t, 1, r.streamEnded())

	report()
	r.heartbeatSent()
	r.heartbeatAnswered()
	assert.Zero(t, r.streamEnded())

	// A heartbeat that was not sent gets no answer: the next answer is the
	// next heartbeat's.
	r.heartbeatSent()
	r.heartbeatNotSent()
	report()
	r.heartbeatSent()
	r.heartbeatAnswered()
	assert.Zero(t, r.streamEnded())

	require.Error(t, r.send(func() error { return errors.New("no stream") }))
	assert.Zero(t, r.streamEnded(), "a failed send is the reporter's to count")
}

// A heartbeat that could not be sent is not waited for.
func TestDenialReports_FailedHeartbeat(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	c.sendHeartbeatMessage() // no stream
	assert.Empty(t, c.denialReports.heartbeats)
	c.setStream(&recordingStream{})
	c.sendHeartbeatMessage()
	assert.Len(t, c.denialReports.heartbeats, 1)
}

// The receive loop takes the lock too: a send that blocks must not hold it.
// A report still being sent is not covered by a heartbeat, and one whose
// stream ended meanwhile is not counted on the next.
func TestDenialReports_BlockedSend(t *testing.T) {
	var r denialReports
	started, release, sent := make(chan struct{}), make(chan struct{}), make(chan error)
	blocked := func() {
		go func() { sent <- r.send(func() error { started <- struct{}{}; <-release; return nil }) }()
		<-started
	}
	blocked()
	r.heartbeatSent()
	r.heartbeatAnswered()
	release <- struct{}{}
	require.NoError(t, <-sent)
	assert.Equal(t, 1, r.streamEnded())

	blocked()
	assert.Zero(t, r.streamEnded())
	release <- struct{}{}
	require.NoError(t, <-sent)
	assert.Zero(t, r.streamEnded())
}
