package plugins

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// panickingProcessor panics halfway through an event of App 13.
type panickingProcessor struct{}

func (panickingProcessor) Process(ev *agenttrace.Event) {
	if ev.Identity.AppID == 13 {
		ev.Parts = append(ev.Parts, agenttrace.PayloadPart{Part: agenttrace.PartResponse, ContentState: agenttrace.StateFull, Data: []byte(edgeContentCanary)})
		panic("cannot process " + edgeContentCanary)
	}
}

// lockedBuffer is a log destination the capture loop writes while the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// An event whose processing panics in the capture loop is sent without its
// content, with the others of its batch, and the loop goes on.
func TestCapture_PanicKeepsTheLoopAndTheOtherEvents(t *testing.T) {
	agenttrace.SetContentProcessor(panickingProcessor{})
	t.Cleanup(func() { agenttrace.SetContentProcessor(nil) })
	logs := &lockedBuffer{}
	prev, level, panics := log.Logger, zerolog.GlobalLevel(), safe.Panics()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	log.Logger = zerolog.New(logs)
	t.Cleanup(func() { log.Logger = prev; zerolog.SetGlobalLevel(level) })

	client := &fakeSyncClient{}
	p := newCapturePlugin(t, client, CaptureSettings{MaxEvents: 10, MaxBytes: 1 << 20, FlushMaxEvents: 3, ChunkMaxBytes: 4 << 20})
	c := p.capture.Load()
	// The loop is done with a batch once it has released it. It has ended before
	// the logger is put back.
	t.Cleanup(func() { p.cancel(); c.flushMu.Lock(); c.flushMu.Unlock() }) //nolint:staticcheck // waits for a flush
	bad := rawEdgeEvent(edgeContentCanary)
	bad.Identity.AppID = 13
	bad.ErrorMessage = edgeContentCanary
	bad.GatewayEvents = []agenttrace.GatewayEvent{{Type: agenttrace.GatewayEventAttempt, Detail: edgeContentCanary}}
	p.BufferCaptureEvents([]*agenttrace.Event{edgeEvent("first"), bad, edgeEvent("last")})
	require.Eventually(t, func() bool { return c.queue.Depth() == 0 }, 5*time.Second, 10*time.Millisecond)

	var sent []*pb.CaptureEventProto
	for _, pulse := range client.capturePulses() {
		wire, err := proto.Marshal(pulse)
		require.NoError(t, err)
		assert.NotContains(t, string(wire), edgeContentCanary)
		sent = append(sent, pulse.CaptureEvents...)
	}
	require.Len(t, sent, 3)
	assert.Equal(t, bad.SpanID.Bytes(), sent[1].SpanId)
	require.Len(t, sent[1].Parts, 1)
	assert.Equal(t, agenttrace.StateDropped, sent[1].Parts[0].ContentState)
	assert.Equal(t, []byte("last"), sent[2].Parts[0].Data)
	assert.Equal(t, uint64(1), c.queue.Dropped(agenttrace.DropPayload))

	p.BufferCaptureEvents([]*agenttrace.Event{edgeEvent("a"), edgeEvent("b"), edgeEvent("c")})
	require.Eventually(t, func() bool { return c.sent.Load() == 6 }, 5*time.Second, 10*time.Millisecond)

	assert.Equal(t, panics+1, safe.Panics())
	assert.Contains(t, logs.String(), bad.SpanID.String())
	assert.Contains(t, logs.String(), "panickingProcessor")
	assert.NotContains(t, logs.String(), edgeContentCanary)
}

// An event that can't be converted is dropped and counted, and nothing is sent for it.
func TestCapture_PanicInConversionDropsTheEvent(t *testing.T) {
	c := &captureOutbox{settings: CaptureSettings{ChunkMaxBytes: 4 << 20}, queue: agenttrace.NewQueue(10, 1<<20, 10, nil)}
	var p *AnalyticsPulsePlugin // its edge ID can't be read
	assert.Empty(t, p.chunkCapture(c, []*agenttrace.Event{edgeEvent("a"), edgeEvent("b")}))
	assert.Equal(t, uint64(2), c.queue.Dropped(agenttrace.DropWriteError))
}
