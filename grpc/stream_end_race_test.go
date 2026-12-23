package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// cancelOnHeartbeat ends the stream at the moment a heartbeat is received,
// as an edge that stops right after sending one does: the server is still
// handling the heartbeat while its stream-end cleanup runs.
type cancelOnHeartbeat struct {
	*fakeEdgeStream
}

func (s cancelOnHeartbeat) Recv() (*pb.EdgeMessage, error) {
	m, err := s.fakeEdgeStream.Recv()
	if err == nil && m.GetHeartbeat() != nil {
		s.cancel()
	}
	return m, err
}

// A heartbeat handled while the stream is closing must not bring the edge
// back to "connected" after the close marked it disconnected: the edge is
// gone, and nothing would release it again until the stale sweep. (The
// microgateway cluster E2E saw this as an edge that never showed as
// disconnected after Stop.)
func TestStreamEndAfterAHeartbeatLeavesTheEdgeDisconnected(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-race"
	registerEdge(t, server, edgeID, "default")

	for i := 0; i < 25; i++ {
		stream := newFakeEdgeStream()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = server.SubscribeToChanges(cancelOnHeartbeat{stream})
		}()
		stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default", Version: "test"}}}
		require.Eventually(t, func() bool {
			for _, m := range stream.sent() {
				if m.GetRegistrationResponse() != nil {
					return true
				}
			}
			return false
		}, 5*time.Second, 5*time.Millisecond, "stream registration")

		heartbeat(stream, edgeID)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("stream handler did not return")
		}

		row := streamEdgeRow(t, db, edgeID)
		require.Equal(t, models.EdgeStatusDisconnected, row.Status, "iteration %d: the edge came back after its stream closed (owner %q, session %q)", i, row.OwnerNodeID, row.StreamSessionID)
		require.Empty(t, row.StreamSessionID, "iteration %d", i)
	}
}

// cancelOnRegistration ends the stream at the moment its registration is
// received: the server is still claiming the stream while it closes.
type cancelOnRegistration struct {
	*fakeEdgeStream
}

func (s cancelOnRegistration) Recv() (*pb.EdgeMessage, error) {
	m, err := s.fakeEdgeStream.Recv()
	if err == nil && m.GetRegistration() != nil {
		s.cancel()
	}
	return m, err
}

// The same for a stream that closes while its registration is handled: the
// claim must not outlive the stream, in the database or in the replica's
// own view of its streams.
func TestStreamEndDuringRegistrationLeavesTheEdgeDisconnected(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-race-reg"
	registerEdge(t, server, edgeID, "default")

	for i := 0; i < 25; i++ {
		stream := newFakeEdgeStream()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = server.SubscribeToChanges(cancelOnRegistration{stream})
		}()
		stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default", Version: "test"}}}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("stream handler did not return")
		}

		row := streamEdgeRow(t, db, edgeID)
		require.Equal(t, models.EdgeStatusDisconnected, row.Status, "iteration %d: the edge was claimed by a stream that had closed (owner %q, session %q)", i, row.OwnerNodeID, row.StreamSessionID)
		require.Empty(t, row.StreamSessionID, "iteration %d", i)
		_, local := server.LocalStreams()[edgeID]
		require.False(t, local, "iteration %d: the replica still lists the closed stream", i)
	}
}

// Stop ends the handlers of streams that are still open, so their receive
// loops still run. The handler must not read what the loop writes without
// synchronisation, which only the race detector sees, and only when nothing
// else orders the two: the test waits for the registration by time, not by
// asking the server.
func TestStopWithAnOpenStreamDoesNotRaceWithItsRegistration(t *testing.T) {
	db := setupTestDB(t)
	for i := range 5 {
		server := replicaServer(t, db, "node-a")
		const edgeID = "edge-stop-race"
		if i == 0 {
			registerEdge(t, server, edgeID, "default")
		}
		stream := newFakeEdgeStream()
		t.Cleanup(stream.cancel)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = server.SubscribeToChanges(stream)
		}()
		stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default", Version: "test"}}}
		time.Sleep(200 * time.Millisecond)
		server.Stop()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("stream handler did not return")
		}
	}
}

// Stop releases a registered edge although its stream is still open: the
// handler does not wait for a Recv that ends only when the stream does.
func TestStopReleasesTheEdgeOfAnOpenStream(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-stop"
	registerEdge(t, server, edgeID, "default")
	stream := newFakeEdgeStream()
	t.Cleanup(stream.cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.SubscribeToChanges(stream)
	}()
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default", Version: "test"}}}
	require.Eventually(t, func() bool { return len(stream.sent()) > 0 }, 30*time.Second, 5*time.Millisecond, "stream registration")
	require.Equal(t, models.EdgeStatusConnected, streamEdgeRow(t, db, edgeID).Status)

	server.Stop()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("stream handler did not return")
	}
	require.NoError(t, stream.ctx.Err(), "the stream is still open")
	row := streamEdgeRow(t, db, edgeID)
	require.Equal(t, models.EdgeStatusDisconnected, row.Status)
	require.Empty(t, row.StreamSessionID)
	_, local := server.LocalStreams()[edgeID]
	require.False(t, local)
}
