package grpc

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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

// within fails the test when done is not closed in time.
func within(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "timeout waiting for "+what)
	}
}

// waitReceivers waits until nothing of the edge streams runs any more.
func waitReceivers(t *testing.T, server *ControlServer) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.receivers.Wait()
	}()
	within(t, done, "the receive loops and event bridges")
}

// edgeRowHold can hold up a statement on edge_instances.
type edgeRowHold struct {
	callback atomic.Pointer[func(*gorm.DB)]
}

// newEdgeRowHold is for statements of kind op ("query" or "update"). It must
// come before the server: gorm's callbacks cannot be changed while the
// server's goroutines use the database.
func newEdgeRowHold(t *testing.T, db *gorm.DB, op string) *edgeRowHold {
	t.Helper()
	h := &edgeRowHold{}
	callback := func(tx *gorm.DB) {
		if f := h.callback.Load(); f != nil && tx.Statement.Table == "edge_instances" {
			(*f)(tx)
		}
	}
	var err error
	if op == "query" {
		err = db.Callback().Query().Before("*").Register("test:hold", callback)
	} else {
		err = db.Callback().Update().Before("*").Register("test:hold", callback)
	}
	require.NoError(t, err)
	return h
}

// start makes the first statement from now on for which match holds wait until
// the channel is closed. Reaching it closes held.
func (h *edgeRowHold) start(match func(*gorm.DB) bool, until <-chan struct{}) (held chan struct{}) {
	held = make(chan struct{})
	var once sync.Once
	callback := func(tx *gorm.DB) {
		if !match(tx) {
			return
		}
		once.Do(func() {
			close(held)
			<-until
		})
	}
	h.callback.Store(&callback)
	return held
}

// Stop ends the handler of an open stream while its registration is handled.
// Whatever the registration still does, the edge ends up disconnected and
// nothing of its stream is left.
func TestStopDuringARegistrationLeavesNothingBehind(t *testing.T) {
	const edgeID = "edge-stop-late"
	claim := func(tx *gorm.DB) bool {
		values, ok := tx.Statement.Dest.(map[string]interface{})
		return ok && values["owner_node_id"] == "node-a"
	}
	for _, tc := range []struct {
		name, op  string
		match     func(*gorm.DB) bool
		elsewhere bool // the edge has reconnected to another replica since
		want      string
	}{
		{"before the stream is known", "query", func(*gorm.DB) bool { return true }, false, models.EdgeStatusRegistered}, // it had no stream
		{"before the stream is known, edge elsewhere", "query", func(*gorm.DB) bool { return true }, true, models.EdgeStatusConnected},
		{"before the stream is claimed", "update", claim, false, models.EdgeStatusDisconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTestDB(t)
			hold := newEdgeRowHold(t, db, tc.op)
			server := replicaServer(t, db, "node-a")
			registerEdge(t, server, edgeID, "default")
			release := make(chan struct{})
			held := hold.start(tc.match, release)

			stream := newFakeEdgeStream()
			t.Cleanup(stream.cancel)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = server.SubscribeToChanges(stream)
			}()
			stream.in <- registration(edgeID)
			within(t, held, "the held statement")
			server.Stop()
			within(t, done, "the handler's cleanup")
			if tc.elsewhere {
				_, err := models.ClaimEdgeStream(db, edgeID, "node-b", "newer")
				require.NoError(t, err)
			}
			close(release)
			received := make(chan struct{})
			go func() {
				server.receivers.Wait()
				close(received)
			}()
			select {
			case <-received: // without another Recv: the stream is open
			case <-time.After(30 * time.Second):
				require.Fail(t, "the receive loop goes on", "sent: %v", stream.sent())
			}

			row := streamEdgeRow(t, db, edgeID)
			if tc.elsewhere {
				require.Equal(t, "newer", row.StreamSessionID)
			} else {
				require.Empty(t, row.StreamSessionID)
			}
			require.Equal(t, tc.want, row.Status)
			require.Empty(t, stream.sent(), "nothing is sent on a stream whose handler has returned")
			_, local := server.LocalStreams()[edgeID]
			require.False(t, local)
			server.edgeMutex.RLock()
			conn := server.edgeConnections[edgeID]
			server.edgeMutex.RUnlock()
			if conn != nil {
				require.Error(t, conn.bridgeCtx.Err())
				require.True(t, conn.streamAdapter.IsClosed())
			}
		})
	}
}

// Over gRPC, Stop returns only once the receive loop has cleaned up after a
// claim that came late.
func TestStopWaitsForALateClaim(t *testing.T) {
	db := setupTestDB(t)
	hold := newEdgeRowHold(t, db, "update")
	server := replicaServer(t, db, "node-a")
	rec := &recordingPushes{}
	server.SetPushDelivery(rec)
	const edgeID = "edge-stop-grpc"
	registerEdge(t, server, edgeID, "default")
	release := make(chan struct{})
	held := hold.start(func(tx *gorm.DB) bool {
		values, ok := tx.Statement.Dest.(map[string]interface{})
		return ok && values["owner_node_id"] == "node-a"
	}, release)
	stream, err := isolationHub(t, server).SubscribeToChanges(as(testAuthToken))
	require.NoError(t, err)
	require.NoError(t, stream.Send(registration(edgeID)))
	within(t, held, "the held statement")

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		server.Stop()
	}()
	require.Eventually(t, func() bool { _, closed, _ := rec.snapshot(); return len(closed) == 1 }, 30*time.Second, 5*time.Millisecond, "the handler cleans up")
	select {
	case <-stopped:
		require.Fail(t, "Stop did not wait for the claim")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		require.Fail(t, "Stop did not return")
	}
	row := streamEdgeRow(t, db, edgeID)
	require.Equal(t, models.EdgeStatusDisconnected, row.Status)
	require.Empty(t, row.StreamSessionID)
}

// Neither a receive loop nor a unary call that never ends keeps Stop from
// returning.
func TestStopIsBounded(t *testing.T) {
	grace := stopGracePeriod
	stopGracePeriod = 200 * time.Millisecond
	t.Cleanup(func() { stopGracePeriod = grace })

	for _, stuck := range []string{"receive loop", "unary call"} {
		t.Run(stuck, func(t *testing.T) {
			db := setupTestDB(t)
			op := "query"
			if stuck == "receive loop" {
				op = "update"
			}
			hold := newEdgeRowHold(t, db, op)
			server := replicaServer(t, db, "node-a")
			const edgeID = "edge-stop-stuck"
			registerEdge(t, server, edgeID, "default")
			release := make(chan struct{})
			client := isolationHub(t, server)
			called := make(chan struct{})
			var held chan struct{}
			if stuck == "receive loop" {
				held = hold.start(func(tx *gorm.DB) bool {
					values, ok := tx.Statement.Dest.(map[string]interface{})
					return ok && values["owner_node_id"] == "node-a"
				}, release)
				stream, err := client.SubscribeToChanges(as(testAuthToken))
				require.NoError(t, err)
				require.NoError(t, stream.Send(registration(edgeID)))
				go func() {
					defer close(called)
					for err == nil {
						_, err = stream.Recv()
					}
				}()
			} else {
				held = hold.start(func(*gorm.DB) bool { return true }, release)
				go func() {
					defer close(called)
					_, _ = client.RegisterEdge(as(testAuthToken), &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default"})
				}()
			}
			within(t, held, "the held statement")

			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				server.Stop()
			}()
			select {
			case <-stopped:
			case <-time.After(30 * time.Second):
				t.Error("Stop did not return")
			}
			// Stop ended the stream, or closed the connection: the client is not left
			// waiting.
			select {
			case <-called:
			case <-time.After(30 * time.Second):
				t.Error("the client's call did not end")
			}
			// What was held ends before the database goes.
			close(release)
			within(t, called, "the client's call")
			waitReceivers(t, server)
		})
	}
}

// The handler must not read what the receive loop writes without
// synchronisation, which only the race detector sees, and only when nothing
// else orders the two. So the registration goes on when Stop begins, not when
// the test says so.
func TestStopWithAnOpenStreamDoesNotRaceWithItsRegistration(t *testing.T) {
	db := setupTestDB(t)
	hold := newEdgeRowHold(t, db, "query")
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-stop-race"
	registerEdge(t, server, edgeID, "default")
	held := hold.start(func(*gorm.DB) bool { return true }, server.stopping)
	stream := newFakeEdgeStream()
	t.Cleanup(stream.cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.SubscribeToChanges(stream)
	}()
	stream.in <- registration(edgeID)
	within(t, held, "the held statement")
	server.Stop()
	within(t, done, "the handler")
	stream.cancel()
	waitReceivers(t, server)
	require.NotEqual(t, models.EdgeStatusConnected, streamEdgeRow(t, db, edgeID).Status)
}

func registration(edgeID string) *pb.EdgeMessage {
	return &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: "default", Version: "test"}}}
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

// recvSignal tells when the server asks for the next message, and so is done
// with the one before.
type recvSignal struct {
	*fakeEdgeStream
	next chan struct{}
}

func (s recvSignal) Recv() (*pb.EdgeMessage, error) {
	s.next <- struct{}{}
	return s.fakeEdgeStream.Recv()
}

// An edge stream that is idle when it ends is released once.
func TestStopReleasesAnIdleStreamOnce(t *testing.T) {
	db := setupTestDB(t)
	var releases atomic.Int32
	require.NoError(t, db.Callback().Update().Before("*").Register("test:count", func(tx *gorm.DB) {
		if values, ok := tx.Statement.Dest.(map[string]interface{}); ok && tx.Statement.Table == "edge_instances" && values["status"] == models.EdgeStatusDisconnected {
			releases.Add(1)
		}
	}))
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-idle"
	registerEdge(t, server, edgeID, "default")
	stream := recvSignal{newFakeEdgeStream(), make(chan struct{}, 10)}
	t.Cleanup(stream.cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.SubscribeToChanges(stream)
	}()
	stream.in <- registration(edgeID)
	for range 2 {
		select {
		case <-stream.next:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the registration was not handled")
		}
	}
	server.Stop()
	within(t, done, "the handler")
	stream.cancel()
	waitReceivers(t, server)
	require.EqualValues(t, 1, releases.Load())
	require.Equal(t, models.EdgeStatusDisconnected, streamEdgeRow(t, db, edgeID).Status)
}

// Stop returns only once no event bridge publishes any more.
func TestStopWaitsForTheEventBridges(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	const edgeID = "edge-bridge"
	registerEdge(t, server, edgeID, "default")
	publishing, release := make(chan struct{}), make(chan struct{})
	server.eventBus.Subscribe("slow", func(eventbridge.Event) {
		close(publishing)
		<-release
	})
	stream, err := isolationHub(t, server).SubscribeToChanges(as(testAuthToken))
	require.NoError(t, err)
	require.NoError(t, stream.Send(registration(edgeID)))
	require.NoError(t, stream.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
		Id: "1", Topic: "slow", Origin: edgeID, Dir: int32(eventbridge.DirUp), Payload: []byte("{}")}}}))
	within(t, publishing, "the event")

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		server.Stop()
	}()
	select {
	case <-stopped:
		close(release)
		require.Fail(t, "Stop did not wait for the event")
	case <-time.After(300 * time.Millisecond):
		close(release)
	}
	within(t, stopped, "Stop")
}
