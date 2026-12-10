package grpc

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A heartbeat that lands inside a burst's coalescing window, after a change
// committed but before the checksum recompute that covers it, finds the
// edge "in sync" against the stale expected checksum. It must not advance
// the edge's ack time: with no recorded push, that ack is the pending
// changes baseline, and moving it past the change would hide the change
// while the edge goes on to show Pending (midsommar-clean-bkcz).
func TestHeartbeatInBurstWindowKeepsTheChangePending(t *testing.T) {
	db := setupTestDB(t)
	server := replicaServer(t, db, "node-a")
	old := configRecomputeWindow
	configRecomputeWindow = 2 * time.Second
	t.Cleanup(func() { configRecomputeWindow = old })
	bus := eventbridge.NewBus()
	server.eventBus = bus
	server.subscribeToConfigChanges()
	recomputes := func() int64 { return server.configCoalesce.recomputes.Load() }

	registerEdge(t, server, "edge-b", "")
	stream, stop := connect(t, server, "edge-b", "")
	defer stop()
	edge := streamEdgeRow(t, db, "edge-b")
	require.Equal(t, models.EdgeSyncStatusInSync, edge.SyncStatus)
	require.NotNil(t, edge.LastSyncAck)
	loaded, ack := edge.LoadedChecksum, *edge.LastSyncAck

	// The burst: its first change recomputes at once, the next waits for
	// the end of the window.
	bus.Publish(eventbridge.Event{ID: "first", Topic: topicLLMUpdated, Origin: "studio-1"})
	require.Eventually(t, func() bool { return recomputes() == 1 }, time.Second, 10*time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	llm := &models.LLM{Name: "burst-llm", Vendor: models.OPENAI, Active: true, PrivacyScore: 10}
	require.NoError(t, db.Create(llm).Error)
	bus.Publish(eventbridge.Event{ID: "second", Topic: topicLLMUpdated, Origin: "studio-1"})

	// The heartbeat inside the window, still on the old checksum, which is
	// what the namespace expects until the recompute.
	before := streamEdgeRow(t, db, "edge-b").LastHeartbeat
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_Heartbeat{Heartbeat: &pb.HeartbeatRequest{
		EdgeId: "edge-b", LoadedConfigChecksum: loaded, LoadedConfigVersion: edge.LoadedVersion,
	}}}
	require.Eventually(t, func() bool {
		hb := streamEdgeRow(t, db, "edge-b").LastHeartbeat
		return hb != nil && (before == nil || hb.After(*before))
	}, time.Second, 10*time.Millisecond, "the heartbeat was handled")
	require.EqualValues(t, 1, recomputes(), "the heartbeat landed inside the window")
	after := streamEdgeRow(t, db, "edge-b")
	assert.Equal(t, models.EdgeSyncStatusInSync, after.SyncStatus)
	require.NotNil(t, after.LastSyncAck)
	assert.True(t, after.LastSyncAck.Equal(ack), "an edge staying in sync on the same checksum keeps its ack time")

	// The window's recompute: the edge is Pending and the change is listed.
	require.Eventually(t, func() bool {
		return streamEdgeRow(t, db, "edge-b").SyncStatus == models.EdgeSyncStatusPending
	}, 5*time.Second, 20*time.Millisecond, "the edge shows Pending after the recompute")
	pc, err := services.NewSyncStatusService(db).GetPendingChangesFor("default", nil)
	require.NoError(t, err)
	assert.Equal(t, services.PendingBaselineEdgeAck, pc.Baseline)
	found := false
	for _, c := range pc.Changes {
		if c.Name == llm.Name {
			found = true
		}
	}
	assert.True(t, found, "the burst's change is pending: %+v", pc.Changes)
}
