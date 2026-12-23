package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// lastMessageStream is an edge's stream that ends while its registration is
// being received: Recv returns the message only after the context has ended.
type lastMessageStream struct {
	pb.ConfigurationSyncService_SubscribeToChangesServer
	ctx     context.Context
	message *pb.EdgeMessage
}

func (s *lastMessageStream) Context() context.Context { return s.ctx }

func (s *lastMessageStream) Send(*pb.ControlMessage) error { return s.ctx.Err() }

func (s *lastMessageStream) Recv() (*pb.EdgeMessage, error) {
	<-s.ctx.Done()
	if s.message == nil {
		return nil, s.ctx.Err()
	}
	m := s.message
	s.message = nil
	time.Sleep(50 * time.Millisecond) // a handler that watches the context has seen the end
	return m, nil
}

// A registration that arrives as the stream ends does not race with the
// clean-up (seen by the race detector), and the edge does not stay
// "connected" on a stream that is gone.
func TestSubscribeToChanges_RegistrationAsTheStreamEnds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	server := NewControlServer(&config.Config{HubSpoke: config.HubSpokeConfig{Mode: "control"}}, db)
	edge := &EdgeInstance{EdgeID: "edge-1", Status: "registered"}
	server.edgeInstances["edge-1"] = edge

	ctx, cancel := context.WithCancel(context.Background())
	stream := &lastMessageStream{ctx: ctx, message: &pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{
		Registration: &pb.EdgeRegistrationRequest{EdgeId: "edge-1"}}}}
	done := make(chan error, 1)
	go func() { done <- server.SubscribeToChanges(stream) }()
	time.AfterFunc(20*time.Millisecond, cancel)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the stream's handler did not return")
	}
	assert.Nil(t, stream.message, "the registration was handled first")

	server.edgeMutex.RLock()
	defer server.edgeMutex.RUnlock()
	assert.Equal(t, "disconnected", edge.Status)
	assert.Nil(t, edge.Stream)
}
