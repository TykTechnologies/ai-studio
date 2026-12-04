package grpc

import (
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
)

// recordingStream records what the edge sends.
type recordingStream struct {
	grpclib.ClientStream
	mu   sync.Mutex
	sent []*pb.EdgeMessage
}

func (s *recordingStream) Send(m *pb.EdgeMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, m)
	return nil
}

func (s *recordingStream) Recv() (*pb.ControlMessage, error) { select {} }

// tableRequests returns the hashes of the full-table requests sent.
func (s *recordingStream) tableRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.sent {
		if r := m.GetTokenBindingRequest(); r != nil {
			out = append(out, r.Hash)
		}
	}
	return out
}

func edgeWithTokenBindings(t *testing.T) (*SimpleEdgeClient, *services.TokenBindingStore, *recordingStream) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1", EdgeNamespace: "ns"}}, "test", "h", "t")
	c.SetTokenBindings(store)
	stream := &recordingStream{}
	c.setStream(stream)
	return c, store, stream
}

func bindingsMessage(msg *pb.TokenBindingTable) *pb.ControlMessage {
	return &pb.ControlMessage{Message: &pb.ControlMessage_TokenBindings{TokenBindings: msg}}
}

// A full table, then a delta onto it, apply without a request.
func TestEdgeClient_TokenBindingDeltaApplies(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	first := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: 1, {IssuerID: 1, ClientID: "b"}: 2}
	second := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: 1, {IssuerID: 1, ClientID: "c"}: 3}

	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(first))))
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(first, first.Hash(), second))))

	assert.Equal(t, second.Hash(), store.Hash())
	_, ok := store.Lookup(1, "", "b")
	assert.False(t, ok, "revoked by the delta")
	app, ok := store.Lookup(1, "", "c")
	assert.True(t, ok)
	assert.EqualValues(t, 3, app)
	assert.Empty(t, stream.tableRequests(), "no full table needed")
}

// A delta for a table the edge does not hold: the edge keeps its table and
// asks for the full one.
func TestEdgeClient_TokenBindingDeltaMismatchAsksForFull(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	held := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: 1}
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(held))))

	other := tokenbinding.Table{{IssuerID: 2, ClientID: "x"}: 5}
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(other, other.Hash(), tokenbinding.Table{}))))

	assert.Equal(t, held.Hash(), store.Hash())
	assert.Equal(t, []string{held.Hash()}, stream.tableRequests())
}

// A heartbeat response announcing a hash the edge does not hold makes it
// ask for the full table; the same hash, or none (a control plane without
// token auth, or one that could not read the table), does not.
func TestEdgeClient_HeartbeatTokenBindingHash(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)

	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true}))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash()}))
	assert.Empty(t, stream.tableRequests())

	missed := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: 1}
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: missed.Hash()}))
	assert.Equal(t, []string{store.Hash()}, stream.tableRequests())

	// The full table the request brings ends the mismatch.
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(missed))))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: missed.Hash()}))
	assert.Len(t, stream.tableRequests(), 1)
}

// An edge without a store (none set) ignores the table.
func TestEdgeClient_TokenBindingsWithoutStore(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	stream := &recordingStream{}
	c.setStream(stream)
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(tokenbinding.Table{}))))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: "x"}))
	assert.Empty(t, stream.tableRequests())
}
