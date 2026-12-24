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
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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
	sent := func() error { return nil }
	failed := func() error { return errors.New("no stream") }
	type step = func(*denialReports)
	report := func(r *denialReports) { require.NoError(t, r.send(sent)) }
	heartbeat := func(r *denialReports) { require.NoError(t, r.heartbeat(sent)) }
	answer := (*denialReports).heartbeatAnswered
	for name, tc := range map[string]struct {
		steps       []step
		unconfirmed int
	}{
		"nothing sent":                               {nil, 0},
		"answered":                                   {[]step{report, heartbeat, answer}, 0},
		"no heartbeat":                               {[]step{report, answer}, 1},
		"before and after an unanswered":             {[]step{report, report, heartbeat, report, heartbeat, report, answer}, 2},
		"each answer is of one heartbeat":            {[]step{heartbeat, heartbeat, report, heartbeat, answer, answer}, 1},
		"all answered":                               {[]step{heartbeat, heartbeat, report, heartbeat, answer, answer, answer}, 0},
		"a failed heartbeat has no answer":           {[]step{heartbeat, func(r *denialReports) { require.Error(t, r.heartbeat(failed)) }, report, heartbeat, answer, answer}, 0},
		"a failed report is the reporter's to count": {[]step{func(r *denialReports) { require.Error(t, r.send(failed)) }}, 0},
		// The later heartbeat was sent while the earlier one was failing.
		"a heartbeat fails late": {[]step{func(r *denialReports) {
			require.Error(t, r.heartbeat(func() error { report(r); heartbeat(r); return failed() }))
		}, answer}, 0},
		"a heartbeat fails after its answer": {[]step{func(r *denialReports) {
			require.Error(t, r.heartbeat(func() error { answer(r); report(r); heartbeat(r); return failed() }))
		}, answer}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var r denialReports
			for _, s := range tc.steps {
				s(&r)
			}
			assert.Equal(t, tc.unconfirmed, r.streamEnded())
		})
	}
}

// Heartbeats the control plane does not answer are kept in a list of bounded
// length, and their answers still confirm no report sent after them.
func TestDenialReports_UnansweredHeartbeats(t *testing.T) {
	sent := func() error { return nil }
	const n = 3 * maxUnanswered
	for answers := 0; answers <= n; answers++ {
		var r denialReports
		for range n {
			require.NoError(t, r.send(sent))
			require.NoError(t, r.heartbeat(sent))
		}
		require.Len(t, r.unanswered, maxUnanswered)
		for range answers {
			r.heartbeatAnswered()
		}
		// Heartbeat i covers i reports.
		unconfirmed := r.streamEnded()
		require.GreaterOrEqual(t, unconfirmed, n-answers)
		if answers < maxUnanswered {
			require.Equal(t, n-answers, unconfirmed)
		}
		if answers == n {
			require.Empty(t, r.unanswered)
		}
	}

	var idle denialReports
	for range n {
		require.NoError(t, idle.heartbeat(sent))
	}
	assert.Len(t, idle.unanswered, 1, "no report between them")
}

// blockedSendStream holds a Send until release gives its result.
type blockedSendStream struct {
	recordingStream
	started chan struct{}
	release chan error
}

func (s *blockedSendStream) Send(*pb.EdgeMessage) error {
	s.started <- struct{}{}
	return <-s.release
}

// A heartbeat or report still being sent on a stream that ended changes
// nothing about the next stream's.
func TestDenialReports_StreamReplacedDuringASend(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	c.sendHeartbeatMessage() // no stream
	c.connected.Store(true)
	d := identityaudit.Denial{Code: "delegation_depth_exceeded", AppID: 7}
	for name, tc := range map[string]struct {
		send   func()
		result error
	}{
		"heartbeat fails": {c.sendHeartbeatMessage, errors.New("closed")},
		"heartbeat sent":  {c.sendHeartbeatMessage, nil},
		"report sent":     {func() { assert.NoError(t, c.SendIdentityDenial(d)) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			old := &blockedSendStream{started: make(chan struct{}), release: make(chan error)}
			c.setStream(old)
			ended := c.currentStream()
			done := make(chan struct{})
			go func() { defer close(done); tc.send() }()
			<-old.started
			assert.Zero(t, ended.denials.streamEnded())

			c.setStream(&recordingStream{})
			next := c.currentStream()
			c.sendHeartbeatMessage()
			old.release <- tc.result
			<-done
			require.NoError(t, c.SendIdentityDenial(d))
			c.sendHeartbeatMessage()
			next.denials.heartbeatAnswered()
			assert.Equal(t, 1, next.denials.streamEnded(), "the first heartbeat's answer does not cover the report after it")
		})
	}
}

// answeringStream has one heartbeat answer to receive, then ends.
type answeringStream struct {
	recordingStream
	answered bool
}

func (s *answeringStream) Recv() (*pb.ControlMessage, error) {
	if s.answered {
		return nil, errors.New("EOF")
	}
	s.answered = true
	return &pb.ControlMessage{Message: &pb.ControlMessage_HeartbeatResponse{HeartbeatResponse: &pb.HeartbeatResponse{}}}, nil
}

// The receive loop counts the answers and the end of its own stream.
func TestDenialReports_ReceiveLoop(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	close(c.stopCh) // no reconnect
	c.connected.Store(true)
	c.setStream(&answeringStream{})
	stream := c.currentStream()
	require.NoError(t, c.SendIdentityDenial(identityaudit.Denial{Code: "delegation_depth_exceeded", AppID: 7}))
	c.sendHeartbeatMessage()
	c.handleIncomingMessages()
	assert.Equal(t, 1, stream.denials.confirmed)
	assert.True(t, stream.denials.ended)
}

// The receive loop takes the lock too: a send that blocks must not hold it.
// A report still being sent is not covered by a heartbeat.
func TestDenialReports_BlockedSend(t *testing.T) {
	var r denialReports
	started, release, sent := make(chan struct{}), make(chan struct{}), make(chan error)
	go func() { sent <- r.send(func() error { started <- struct{}{}; <-release; return nil }) }()
	<-started
	require.NoError(t, r.heartbeat(func() error { r.heartbeatAnswered(); return nil }))
	release <- struct{}{}
	require.NoError(t, <-sent)
	assert.Equal(t, 1, r.streamEnded())
}
