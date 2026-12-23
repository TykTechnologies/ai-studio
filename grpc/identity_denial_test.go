package grpc

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
