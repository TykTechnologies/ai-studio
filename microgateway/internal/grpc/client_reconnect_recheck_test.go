package grpc

import (
	"bytes"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	logReconnected   = `"Successfully reconnected to control server"`
	logUnderWay      = `"A reconnection is already under way"`
	logStarting      = `"Starting automatic reconnection to control server with exponential backoff"`
	logBridgeStopped = `"Event bridge stopped for edge client"`
)

// logHook calls hook with every log line, on the goroutine that writes it,
// so a test can hold that goroutine at the line.
type logHook struct{ hook func(line []byte) }

func (h logHook) Write(p []byte) (int, error) {
	h.hook(p)
	return len(p), nil
}

// endableControl ends its first two streams when the test says so and holds
// the later ones open.
type endableControl struct {
	fakeControl
	end [2]chan struct{}
}

func (f *endableControl) SubscribeToChanges(stream grpc.BidiStreamingServer[pb.EdgeMessage, pb.ControlMessage]) error {
	var end chan struct{}
	if n := int(f.streams.Add(1)); n <= len(f.end) {
		end = f.end[n-1]
	}
	select {
	case <-end:
		return status.Error(codes.Unavailable, "stream ended by the test")
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
}

// startEndableControl starts a control plane and an edge connected to it.
// hook sees every log line of the edge.
func startEndableControl(t *testing.T, hook func(fc *endableControl, line []byte)) (*endableControl, *SimpleEdgeClient) {
	t.Helper()
	fc := &endableControl{end: [2]chan struct{}{make(chan struct{}), make(chan struct{})}}

	prev, prevLevel := log.Logger, zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	log.Logger = zerolog.New(logHook{func(line []byte) { hook(fc, line) }})
	t.Cleanup(func() {
		log.Logger = prev
		zerolog.SetGlobalLevel(prevLevel)
	})

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	pb.RegisterConfigurationSyncServiceServer(srv, fc)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	client := NewSimpleEdgeClient(&config.Config{
		HubSpoke: config.HubSpokeConfig{
			EdgeID:            "recheck-edge",
			EdgeNamespace:     "test",
			ControlEndpoint:   lis.Addr().String(),
			AllowInsecure:     true,
			HeartbeatInterval: time.Hour,
		},
	}, "test", "hash", "time")
	client.reconnectInterval = 5 * time.Millisecond
	require.NoError(t, client.Start())
	t.Cleanup(func() { client.Stop() })
	require.Eventually(t, func() bool { return fc.streams.Load() == 1 }, 5*time.Second, time.Millisecond, "the first stream")
	return fc, client
}

// A stream can end while the reconnect that opened it is still finishing:
// its own request to reconnect finds the guard taken. The edge must
// reconnect all the same.
func TestSimpleEdgeClient_StreamEndsBeforeReconnectIsComplete(t *testing.T) {
	var (
		held     sync.Once
		refused  sync.Once
		isHeld   atomic.Bool
		underWay = make(chan struct{})
	)
	fc, client := startEndableControl(t, func(fc *endableControl, line []byte) {
		switch {
		case bytes.Contains(line, []byte(logReconnected)):
			// The reconnecting goroutine, with the second stream open and
			// the guard held: end the stream, and go on only after its
			// request to reconnect was turned away.
			held.Do(func() {
				close(fc.end[1])
				select {
				case <-underWay:
					isHeld.Store(true)
				case <-time.After(10 * time.Second):
				}
			})
		case bytes.Contains(line, []byte(logUnderWay)):
			refused.Do(func() { close(underWay) })
		}
	})

	close(fc.end[0])

	require.Eventually(t, func() bool {
		return fc.streams.Load() == 3 && client.ControlLink().Connected
	}, 15*time.Second, 5*time.Millisecond, "the edge never reconnected after its second stream")
	assert.True(t, isHeld.Load(), "the second stream ended while the reconnect was finishing")
	require.Eventually(t, func() bool { return !client.reconnecting.Load() }, 5*time.Second, time.Millisecond)
	assert.EqualValues(t, 3, fc.streams.Load(), "one reconnect per ended stream")
}

// The receive loop of an ended stream clears the client's per-stream state.
// A reconnect that starts while it does so must wait for it, or the old
// loop would clear the state of the new stream.
func TestSimpleEdgeClient_ReconnectWaitsForTheEndedStream(t *testing.T) {
	var (
		starts, stops atomic.Int32
		cleaning      atomic.Bool
		overlapped    atomic.Bool
		third         = make(chan struct{})
		bridgeStopped = make(chan struct{})
	)
	fc, client := startEndableControl(t, func(fc *endableControl, line []byte) {
		switch {
		case bytes.Contains(line, []byte(logStarting)):
			if starts.Add(1) == 2 {
				overlapped.Store(cleaning.Load())
				close(third)
			}
		case bytes.Contains(line, []byte(logReconnected)):
			// Finish the reconnect only once the second stream's receive
			// loop is in its cleanup.
			if stops.Load() == 1 {
				close(fc.end[1])
				<-bridgeStopped
			}
		case bytes.Contains(line, []byte(logBridgeStopped)):
			if stops.Add(1) == 2 {
				cleaning.Store(true)
				close(bridgeStopped)
				// Time for a reconnect that does not wait to show itself.
				select {
				case <-third:
				case <-time.After(200 * time.Millisecond):
				}
				cleaning.Store(false)
			}
		}
	})

	close(fc.end[0])

	require.Eventually(t, func() bool {
		return fc.streams.Load() == 3 && client.ControlLink().Connected
	}, 15*time.Second, 5*time.Millisecond, "the edge never reconnected after its second stream")
	assert.False(t, overlapped.Load(), "the reconnect started before the ended stream was cleaned up")
}
