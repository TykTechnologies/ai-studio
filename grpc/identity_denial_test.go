package grpc

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
)

type denialReport struct {
	d    identityaudit.Denial
	edge services.IdentityDenialEdge
}

type fakeDenialRecorder struct {
	mu  sync.Mutex
	got []denialReport
}

func (f *fakeDenialRecorder) RecordIdentityDenial(_ context.Context, d identityaudit.Denial, edge *services.IdentityDenialEdge) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, denialReport{d, *edge})
	return nil
}

func (f *fakeDenialRecorder) all() []denialReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]denialReport(nil), f.got...)
}

// TAS-119 (znqr.18): an edge's refusal report is recorded as that of the
// edge whose stream it came on, whatever it says; the hub limits it again,
// drops what is not a valid report, and never puts it on its event bus.
func TestEdgeIdentityDenialReports(t *testing.T) {
	server, _ := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	rec := &fakeDenialRecorder{}
	server.SetIdentityDenialRecorder(rec)
	var onBus sync.Map
	server.eventBus.SubscribeAll(func(ev eventbridge.Event) { onBus.Store(ev.Topic, true) })

	registerEdge(t, server, "edge-1", "default")
	stream := newFakeEdgeStream()
	defer stream.cancel()
	go func() { _ = server.SubscribeToChanges(stream) }()
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{Registration: &pb.EdgeRegistrationRequest{EdgeId: "edge-1", EdgeNamespace: "default", Version: "test"}}}
	send := func(topic string, payload []byte) {
		stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
			Id: "x", Topic: topic, Origin: "edge-other", Dir: int32(eventbridge.DirUp), Payload: payload}}}
	}
	report := func(d identityaudit.Denial) {
		b, err := json.Marshal(d)
		require.NoError(t, err)
		send(eventbridge.IdentityDenialTopic, b)
	}

	send(eventbridge.IdentityDenialTopic, []byte("{"))
	report(identityaudit.Denial{Code: authidentity.ErrSubjectRequired, AppID: 1})
	report(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 1, Suppressed: -5})
	report(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 1, ResourceType: strings.Repeat("x", 1<<20)})
	send(eventbridge.IdentityDenialTopic, []byte(`{"code":"delegation_depth_exceeded","app_id":7,"edge_id":"edge-other","namespace":"eu"}`))
	for range 50 {
		report(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 7})
	}
	report(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 8})
	send("test.sentinel", []byte(`{}`))

	require.Eventually(t, func() bool { _, ok := onBus.Load("test.sentinel"); return ok }, 5*time.Second, 10*time.Millisecond)
	stream.cancel()
	waitReceivers(t, server) // and with them the reports being recorded
	got := rec.all()
	require.Len(t, got, 2, "one per App: the burst is one record")
	for _, r := range got {
		assert.Equal(t, "edge-1", r.edge.EdgeID)
		assert.Equal(t, "default", r.edge.Namespace)
	}
	assert.ElementsMatch(t, []uint{7, 8}, []uint{got[0].d.AppID, got[1].d.AppID})
	_, seen := onBus.Load(eventbridge.IdentityDenialTopic)
	assert.False(t, seen, "a report never reaches the event bus")
}

// Reports from an unlicensed namespace's edges are dropped.
func TestEdgeIdentityDenialReports_UnlicensedNamespace(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	rec := &fakeDenialRecorder{}
	server.SetIdentityDenialRecorder(rec)
	payload, err := json.Marshal(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 7})
	require.NoError(t, err)
	for _, ns := range []string{"team-b", "team-a"} {
		conn := &EdgeInstanceConnection{EdgeID: "edge-" + ns, Namespace: ns, identityDenials: server.edgeIdentityDenials("edge-"+ns, ns)}
		server.handleIdentityDenialFrame(conn, payload)
		conn.identityDenials.Close() // waits for what is being recorded
	}
	got := rec.all()
	require.Len(t, got, 1)
	assert.Equal(t, "team-a", got[0].edge.Namespace)
}

type slowDenialRecorder struct {
	fakeDenialRecorder
	started, release chan struct{}
}

func (r *slowDenialRecorder) RecordIdentityDenial(ctx context.Context, d identityaudit.Denial, edge *services.IdentityDenialEdge) error {
	close(r.started)
	<-r.release
	return r.fakeDenialRecorder.RecordIdentityDenial(ctx, d, edge)
}

// A report still being recorded when the stream ends is waited for by
// receivers, and so by Stop, after which the audit trail stops; the edge is shown as disconnected
// without waiting.
func TestStreamEndWaitsForAnIdentityDenialBeingRecorded(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	rec := &slowDenialRecorder{started: make(chan struct{}), release: make(chan struct{})}
	server.SetIdentityDenialRecorder(rec)
	registerEdge(t, server, "edge-1", "default")
	stream := newFakeEdgeStream()
	handler := make(chan struct{})
	go func() {
		defer close(handler)
		_ = server.SubscribeToChanges(stream)
	}()
	stream.in <- registration("edge-1")
	payload, err := json.Marshal(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 7})
	require.NoError(t, err)
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{Topic: eventbridge.IdentityDenialTopic, Payload: payload}}}
	within(t, rec.started, "the report")

	stream.cancel()
	within(t, handler, "the handler")
	assert.Equal(t, models.EdgeStatusDisconnected, streamEdgeRow(t, db, "edge-1").Status)
	// Stop waits for the same loops, but only once it has a listener.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		server.receivers.Wait()
	}()
	select {
	case <-stopped:
		t.Fatal("did not wait for the report")
	case <-time.After(200 * time.Millisecond):
	}
	close(rec.release)
	within(t, stopped, "the end of the stream")
	assert.Len(t, rec.all(), 1)
}

// What an edge sends is limited before it is looked at: the number of
// reports, their size, and how often its license is read.
func TestIdentityDenialIntake(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	payload := func(d identityaudit.Denial) []byte {
		b, err := json.Marshal(d)
		require.NoError(t, err)
		return b
	}
	valid := payload(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 7})
	// setup gives a connection, and what was recorded once it is closed.
	setup := func(ns string) (*EdgeInstanceConnection, func() []denialReport) {
		rec := &fakeDenialRecorder{}
		server.SetIdentityDenialRecorder(rec)
		conn := &EdgeInstanceConnection{EdgeID: "edge-1", Namespace: ns, identityDenials: server.edgeIdentityDenials("edge-1", ns)}
		return conn, func() []denialReport { conn.identityDenials.Close(); return rec.all() }
	}

	t.Run("number", func(t *testing.T) {
		conn, recorded := setup("team-a")
		for range maxDenialFrames + 5 {
			server.handleIdentityDenialFrame(conn, []byte("{"))
		}
		server.handleIdentityDenialFrame(conn, valid)
		assert.Equal(t, 6, conn.denialIntake.held, "counted for the log")
		conn.denialIntake.windowStart = time.Now().Add(-identityaudit.Interval)
		server.handleIdentityDenialFrame(conn, valid)
		assert.Zero(t, conn.denialIntake.held, "logged")
		assert.Len(t, recorded(), 1, "only the one of the next interval")
	})

	t.Run("size", func(t *testing.T) {
		conn, recorded := setup("team-a")
		server.handleIdentityDenialFrame(conn, payload(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 8, Detail: strings.Repeat("x", maxDenialPayload)}))
		// The largest report an edge sends: control characters take the most
		// room in JSON.
		long := strings.Repeat("\x01", 1<<20)
		d := identityaudit.Denial{Code: authidentity.ErrInsufficientIdentityAssurance, Detail: long, AppID: math.MaxUint32, AgentID: math.MaxUint32, UserID: math.MaxUint32,
			ActorID: long, ActorIssuer: long, SubjectID: long, SubjectIssuer: long, ActorVerification: authidentity.Verification(long), SubjectVerification: authidentity.Verification(long),
			ResourceType: "semantic_router", ResourceID: math.MaxUint32, RequestID: long, Suppressed: math.MaxInt32}
		require.True(t, services.BoundEdgeDenial(&d))
		server.handleIdentityDenialFrame(conn, payload(d))
		got := recorded()
		require.Len(t, got, 1)
		assert.Equal(t, uint(math.MaxUint32), got[0].d.AppID)
		assert.Equal(t, d, got[0].d, "cut once, not again")
	})

	t.Run("license", func(t *testing.T) {
		conn, recorded := setup("team-b")
		server.handleIdentityDenialFrame(conn, valid)
		// The answer is kept, whatever the license says now.
		conn.Namespace = "team-a"
		server.handleIdentityDenialFrame(conn, valid)
		appID := uint(8)
		next := func() {
			appID++
			server.handleIdentityDenialFrame(conn, payload(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: appID}))
		}
		conn.denialIntake.licensedAt = time.Now().Add(-unlicensedKept)
		next() // a no is read again soon: a failed read looks the same
		conn.Namespace = "team-b"
		conn.denialIntake.licensedAt = time.Now().Add(-unlicensedKept)
		next() // a yes is kept longer
		conn.denialIntake.licensedAt = time.Now().Add(-identityaudit.Interval)
		next()
		var apps []uint
		for _, r := range recorded() {
			apps = append(apps, r.d.AppID)
		}
		assert.ElementsMatch(t, []uint{9, 10}, apps)
	})
}

// Reports held back when the stream ends are logged then: no later report
// does it.
func TestIdentityDenialsHeldAreLoggedAtStreamEnd(t *testing.T) {
	var logs lockedBuffer
	prev := logger.Log.Logger()
	logger.Use(zerolog.New(&logs))
	t.Cleanup(func() { logger.Use(prev) })
	server, _ := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	registerEdge(t, server, "edge-1", "default")
	stream := newFakeEdgeStream()
	handler := make(chan struct{})
	go func() {
		defer close(handler)
		_ = server.SubscribeToChanges(stream)
	}()
	stream.in <- registration("edge-1")
	event := func(topic string) *pb.EdgeMessage {
		return &pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{Id: "x", Topic: topic, Dir: int32(eventbridge.DirUp), Payload: []byte("{}")}}}
	}
	for range maxDenialFrames + 3 {
		stream.in <- event(eventbridge.IdentityDenialTopic)
	}
	handled := make(chan struct{})
	server.eventBus.SubscribeAll(func(ev eventbridge.Event) {
		if ev.Topic == "test.sentinel" {
			close(handled)
		}
	})
	stream.in <- event("test.sentinel")
	within(t, handled, "the reports")
	const held = "An edge sent too many identity refusal reports"
	assert.NotContains(t, logs.String(), held)
	stream.cancel()
	within(t, handler, "the handler")
	waitReceivers(t, server)
	assert.Contains(t, logs.String(), held)
	assert.Contains(t, logs.String(), `"reports":3`)
}
