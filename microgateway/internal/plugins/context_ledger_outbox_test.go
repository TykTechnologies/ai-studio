package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func ledgerPlugin(client pb.ConfigurationSyncServiceClient) (*AnalyticsPulsePlugin, *ledgerOutbox) {
	p := newRetryPlugin(nil, PulsePluginConfig{})
	p.clients, p.bootID = staticClient{client}, "boot"
	o := &ledgerOutbox{on: func() bool { return true }, kick: make(chan struct{}, 1), maxBytes: ledgerQueueBytes} // no loop: the test flushes
	p.ledger.Store(o)
	return p, o
}

func ledgerEntry(id string) *capture.Entry {
	return &capture.Entry{
		Call: models.LedgerCall{RequestID: id, SessionID: "s", CalledAt: time.Now()},
		Blocks: []capture.Block{{LedgerBlock: models.LedgerBlock{Name: "Read"},
			Content: contextledger.Block{Body: "secret content"}}},
		Tools:     []models.ToolSighting{{Server: "docs", Tool: "search", HashVersion: 1, Hash: []byte("hash"), Flags: []string{contextledger.FlagTags}}},
		Files:     []models.FileSighting{{Name: "CLAUDE.md", HashVersion: 1, Hash: []byte("file"), PathHash: []byte("path"), Confidence: "high"}},
		AgentType: "claude_code", SpanID: []byte("spanspan"),
	}
}

func ledgerIDs(pulses []*pb.AnalyticsPulse) (ids []string) {
	for _, p := range pulses {
		for _, c := range p.LedgerCalls {
			ids = append(ids, c.RequestId)
		}
	}
	return ids
}

// Rows wait through an outage and arrive once and in order. A batch without an
// acknowledgement is sent again as it was, and newer rows under another number.
func TestLedgerOutbox_Outage(t *testing.T) {
	client := &fakeSyncClient{failures: 2}
	p, o := ledgerPlugin(client)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("1")))
	require.True(t, p.BufferLedgerEntry(ledgerEntry("2")))
	p.flushLedger(context.Background(), o)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("3")))
	p.flushLedger(context.Background(), o)
	require.Len(t, client.pulses, 2)
	p.flushLedger(context.Background(), o)
	require.Len(t, client.pulses, 4)
	first := client.pulses[0]
	for _, again := range client.pulses[1:3] {
		assert.Equal(t, first.SequenceNumber, again.SequenceNumber)
		assert.Equal(t, []string{"1", "2"}, ledgerIDs([]*pb.AnalyticsPulse{again}))
	}
	last := client.pulses[3]
	assert.NotEqual(t, first.SequenceNumber, last.SequenceNumber)
	assert.Equal(t, []string{"3"}, ledgerIDs([]*pb.AnalyticsPulse{last}))
	for _, pulse := range client.pulses {
		assert.Equal(t, "boot", pulse.BootId)
		assert.Equal(t, "edge-1", pulse.EdgeId)
		assert.NotContains(t, pulse.String(), "secret content")
		for _, c := range pulse.LedgerCalls {
			assert.Equal(t, []any{"claude_code", []byte("spanspan"), uint32(1)}, []any{c.AgentType, c.SpanId, c.ToolPinVersion})
			require.Len(t, c.InstructionFiles, 1)
			assert.Equal(t, []any{uint32(1), "CLAUDE.md", []byte("file"), []byte("path"), "high"}, []any{c.InstructionFileVersion,
				c.InstructionFiles[0].Name, c.InstructionFiles[0].Hash, c.InstructionFiles[0].PathHash, c.InstructionFiles[0].Confidence})
			require.Len(t, c.ToolDefinitions, 1)
			assert.Equal(t, []any{"docs", "search", []byte("hash"), []string{contextledger.FlagTags}},
				[]any{c.ToolDefinitions[0].Server, c.ToolDefinitions[0].Tool, c.ToolDefinitions[0].Hash, c.ToolDefinitions[0].Flags})
		}
	}
	assert.Zero(t, o.bytes)
	p.flushLedger(context.Background(), o)
	assert.Len(t, client.pulses, 4, "nothing left to send")
}

// ledgerlessHub takes usage at once and fails every ledger pulse, or refuses it.
type ledgerlessHub struct {
	limitedHub
	refuse bool
	stuck  chan struct{} // when set, a ledger pulse hangs until its context ends
	failed atomic.Int32
}

func (h *ledgerlessHub) SendAnalyticsPulse(ctx context.Context, pulse *pb.AnalyticsPulse, opts ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	if len(pulse.LedgerCalls) == 0 {
		return h.limitedHub.SendAnalyticsPulse(ctx, pulse, opts...)
	}
	h.failed.Add(1)
	if h.stuck != nil {
		close(h.stuck)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if h.refuse {
		return &pb.AnalyticsPulseResponse{Message: "no"}, nil
	}
	return nil, errors.New("not stored")
}

// A hub that fails, refuses or never answers ledger pulses gets usage pulses as
// ever: at the first attempt, without the ledger's rows, and usage that is still
// to come is not treated as in an outage.
func TestLedgerOutbox_HubWithoutLedgerTakesUsage(t *testing.T) {
	for name, hub := range map[string]*ledgerlessHub{
		"fails": {}, "refuses": {refuse: true}, "hangs": {stuck: make(chan struct{})},
	} {
		t.Run(name, func(t *testing.T) {
			p, o := ledgerPlugin(hub)
			p.config.MaxBacklogBytes = 1 << 20
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			require.True(t, p.BufferLedgerEntry(ledgerEntry("1")))
			done := make(chan struct{})
			go func() { p.flushLedger(ctx, o); close(done) }()
			if hub.stuck != nil {
				<-hub.stuck // usage goes out while the ledger pulse hangs
			} else {
				<-done
			}
			for i := range 3 {
				bufferOneOfEach(p, fmt.Sprint(i), time.Now())
				p.sendPulse()
			}
			assert.Equal(t, 3, hub.calls)
			assert.Equal(t, []string{"0", "1", "2"}, hub.requestIDs())
			p.bufferMutex.Lock()
			assert.False(t, p.spillModeLocked())
			p.bufferMutex.Unlock()
			cancel()
			<-done
			assert.EqualValues(t, 1, hub.failed.Load(), "one attempt a flush")
			want := 1
			if hub.refuse {
				want = 0 // it would be refused again
			}
			assert.Len(t, o.queue, want)
		})
	}
}

// After a batch the hub did not take, the timer brings the next attempt, however
// many calls are added until then. Stopping makes one more.
func TestLedgerOutbox_FailedBatchWaitsForTheTimer(t *testing.T) {
	hub := &ledgerlessHub{}
	p, _ := ledgerPlugin(hub)
	p.ledger.Store(nil)
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.EnableLedger(func() bool { return true })
	for i := range 2 * ledgerBatchCalls {
		require.True(t, p.BufferLedgerEntry(ledgerEntry(fmt.Sprint(i))))
	}
	require.Eventually(t, func() bool { return hub.failed.Load() > 0 }, 5*time.Second, time.Millisecond)
	for range 300 {
		require.True(t, p.BufferLedgerEntry(ledgerEntry("more")))
		time.Sleep(time.Millisecond)
	}
	attempts := hub.failed.Load()
	assert.LessOrEqual(t, attempts, int32(2), "a call may ask for a batch just before it is made up")
	require.NoError(t, p.Stop())
	assert.Equal(t, attempts+1, hub.failed.Load())
}

// After an outage the usage that waited goes first.
func TestLedgerOutbox_UsageFirst(t *testing.T) {
	for _, backlog := range []int64{0, 1 << 20} { // held batch, or backlog
		client := &fakeSyncClient{failures: 1}
		p, o := ledgerPlugin(client)
		p.config.MaxBacklogBytes = backlog
		require.True(t, p.BufferLedgerEntry(ledgerEntry("ledger")))
		bufferOneOfEach(p, "usage", time.Now())
		p.sendPulse()
		p.flushLedger(context.Background(), o)
		require.Len(t, client.pulses, 1, "the ledger waits")
		p.sendPulse()
		p.flushLedger(context.Background(), o)
		require.Len(t, client.pulses, 3)
		assert.Equal(t, "usage", client.pulses[1].AnalyticsEvents[0].RequestId)
		assert.Empty(t, client.pulses[1].LedgerCalls)
		assert.Equal(t, []string{"ledger"}, ledgerIDs(client.pulses[2:]))
	}
}

// slowHub answers a usage pulse only when told to, and fails the first ones.
type slowHub struct {
	limitedHub
	inFlight, answer chan struct{}
	failures         int
}

func (h *slowHub) SendAnalyticsPulse(ctx context.Context, pulse *pb.AnalyticsPulse, opts ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	if len(pulse.LedgerCalls) == 0 {
		h.inFlight <- struct{}{}
		<-h.answer
		if h.failures > 0 {
			h.failures--
			return nil, errors.New("hub unreachable")
		}
	}
	return h.limitedHub.SendAnalyticsPulse(ctx, pulse, opts...)
}

// Usage also waits, and goes first, while a pulse that failed is tried again.
func TestLedgerOutbox_UsageIsRetried(t *testing.T) {
	hub := &slowHub{inFlight: make(chan struct{}), answer: make(chan struct{}), failures: 1}
	p, o := ledgerPlugin(hub)
	p.config.MaxRetries = 1
	require.True(t, p.BufferLedgerEntry(ledgerEntry("ledger")))
	bufferOneOfEach(p, "usage", time.Now())
	sent := make(chan struct{})
	go func() { p.sendPulse(); close(sent) }()
	<-hub.inFlight
	hub.answer <- struct{}{}
	<-hub.inFlight // the second attempt
	p.flushLedger(context.Background(), o)
	assert.Empty(t, hub.pulses())
	hub.answer <- struct{}{}
	<-sent
	p.flushLedger(context.Background(), o)
	assert.Equal(t, []string{"ledger"}, ledgerIDs(hub.pulses()))
}

// Steady usage on a healthy hub does not hold up the ledger: its rows arrive
// while a usage pulse is in flight, more is buffered, and a large batch is
// being sent in parts.
func TestLedgerOutbox_SteadyUsage(t *testing.T) {
	hub := &slowHub{inFlight: make(chan struct{}), answer: make(chan struct{})}
	p, o := ledgerPlugin(hub)
	p.config.MaxBacklogBytes = 1 << 20
	var want []string
	for i := range 5 {
		id := fmt.Sprint(i)
		want = append(want, id)
		bufferOneOfEach(p, id, time.Now())
		sent := make(chan struct{})
		go func() { p.sendPulse(); close(sent) }()
		<-hub.inFlight
		bufferOneOfEach(p, "next", time.Now())
		p.bufferMutex.Lock()
		p.held = &heldPulse{snap: pulseSnapshot{budget: []BudgetUsageBuffer{{AppID: 1}}}, seq: 1000} // as splitTooLarge leaves it
		p.bufferMutex.Unlock()
		require.True(t, p.BufferLedgerEntry(ledgerEntry(id)))
		p.flushLedger(context.Background(), o)
		require.Equal(t, want, ledgerIDs(hub.pulses()))
		p.bufferMutex.Lock()
		p.held = nil
		p.bufferMutex.Unlock()
		hub.answer <- struct{}{}
		<-sent
	}
}

// What is queued when the hub turns the ledger off is not sent.
func TestLedgerOutbox_Off(t *testing.T) {
	client := &fakeSyncClient{}
	p, o := ledgerPlugin(client)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("1")))
	o.on = func() bool { return false }
	p.flushLedger(context.Background(), o)
	assert.Empty(t, client.pulses)
	assert.Empty(t, o.queue)
	assert.Zero(t, o.bytes)
}

func TestLedgerOutbox_Full(t *testing.T) {
	client := &fakeSyncClient{failures: 1}
	p, o := ledgerPlugin(client)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("1")))
	o.maxBytes = 2*o.bytes + 1
	require.True(t, p.BufferLedgerEntry(ledgerEntry("2")))
	p.flushLedger(context.Background(), o)
	assert.False(t, p.BufferLedgerEntry(ledgerEntry("3")), "the calls it has stay")
	assert.Zero(t, o.refused, "logged")
	for n := range 3 {
		assert.False(t, p.BufferLedgerEntry(ledgerEntry("3")))
		assert.Equal(t, n+1, o.refused, "not logged again so soon")
	}
	o.loggedFull = time.Now().Add(-ledgerFullLogEvery)
	assert.False(t, p.BufferLedgerEntry(ledgerEntry("3")))
	assert.Zero(t, o.refused, "logged, with those since the last time")
	bufferOneOfEach(p, "usage", time.Now())
	p.bufferMutex.Lock()
	assert.Equal(t, 5, p.totalBufferedLocked(), "usage has its own room")
	p.bufferMutex.Unlock()
	p.flushLedger(context.Background(), o)
	assert.True(t, p.BufferLedgerEntry(ledgerEntry("4")), "there is room again")
	p.flushLedger(context.Background(), o)
	assert.Equal(t, []string{"1", "2", "4"}, ledgerIDs(client.pulses[1:]))

	off, _ := ledgerPlugin(client)
	off.ledger.Store(nil)
	assert.False(t, off.BufferLedgerEntry(ledgerEntry("5")))
}

// Calls that are not taken, and those given up later, are counted.
func TestLedgerOutbox_CountsWhatIsLost(t *testing.T) {
	served := metrics.Init()
	t.Cleanup(func() { metrics.Init() })
	p, o := ledgerPlugin(&fakeSyncClient{})
	require.True(t, p.BufferLedgerEntry(ledgerEntry("1")))
	require.True(t, p.BufferLedgerEntry(ledgerEntry("2")))
	o.maxBytes = o.bytes

	ledger := capture.New(p.BufferLedgerEntry, capture.Options{})
	key, err := contextledger.NewKey(1, make([]byte, contextledger.KeySize))
	require.NoError(t, err)
	ledger.SetKey(key, 1)
	ledger.Record(&capture.Call{
		Row:      models.LedgerCall{SessionID: "s", WireFormat: contextledger.FormatAnthropic, CalledAt: time.Now(), UncachedTokens: 5},
		Request:  []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		Response: func() ([]contextledger.Block, error) { return nil, nil },
	})
	require.NoError(t, ledger.Close(context.Background()))
	o.on = func() bool { return false }
	p.flushLedger(context.Background(), o)

	got := httptest.NewRecorder()
	served.ServeHTTP(got, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	assert.Regexp(t, `aistudio_ledger_calls_total\{[^}]*outcome="sink_full"[^}]*\} 1\n`, got.Body.String())
	assert.Regexp(t, `aistudio_ledger_calls_total\{[^}]*outcome="not_delivered"[^}]*\} 2\n`, got.Body.String())
}

// A batch above the control plane's limit goes out in parts, each once, and a
// call that is too large by itself does not hold up the others.
func TestLedgerOutbox_TooLarge(t *testing.T) {
	hub := &limitedHub{limit: 1500}
	p, o := ledgerPlugin(hub)
	var want []string
	for i := range 40 {
		id := fmt.Sprint(i)
		e := ledgerEntry(id)
		if i == 20 {
			e.Call.StaticSet = bytes.Repeat([]byte{1}, 2000)
		} else {
			want = append(want, id)
		}
		require.True(t, p.BufferLedgerEntry(e))
	}
	p.flushLedger(context.Background(), o)
	assert.Equal(t, want, ledgerIDs(hub.pulses()))
	assert.Greater(t, len(hub.pulses()), 1)
	assert.Zero(t, o.bytes)
}

func TestLedgerOutbox_BatchSize(t *testing.T) {
	hub := &limitedHub{}
	p, o := ledgerPlugin(hub)
	for i := range ledgerBatchCalls + 1 {
		require.True(t, p.BufferLedgerEntry(ledgerEntry(fmt.Sprint(i))))
	}
	assert.Len(t, o.kick, 1, "a full batch does not wait for the timer")
	p.flushLedger(context.Background(), o)
	require.Len(t, hub.pulses(), 2)
	assert.Len(t, hub.pulses()[0].LedgerCalls, ledgerBatchCalls)
}

// Rows older than edge_retention_hours are dropped, a batch that was sent only
// as a whole: the hub may have it under its number.
func TestLedgerOutbox_Expires(t *testing.T) {
	client := &fakeSyncClient{failures: 1}
	p, o := ledgerPlugin(client)
	for _, id := range []string{"1", "2"} {
		require.True(t, p.BufferLedgerEntry(ledgerEntry(id)))
	}
	p.flushLedger(context.Background(), o)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("3")))
	old := time.Now().Add(-25 * time.Hour)
	o.queue[0].at = old
	o.expire(time.Now().Add(-24 * time.Hour))
	assert.Len(t, o.queue, 3)
	o.queue[1].at = old
	p.flushLedger(context.Background(), o)
	assert.Equal(t, []string{"3"}, ledgerIDs(client.pulses[1:]))
	assert.NotEqual(t, client.pulses[0].SequenceNumber, client.pulses[1].SequenceNumber)
}

// The loop delivers without a flush by hand, and stopping the plugin sends what
// is left.
func TestLedgerOutbox_LoopAndStop(t *testing.T) {
	hub := &limitedHub{}
	p, _ := ledgerPlugin(hub)
	p.ledger.Store(nil)
	p.ctx, p.cancel = context.WithCancel(context.Background())
	on := func() bool { return true }
	p.EnableLedger(on)
	o := p.ledger.Load()
	p.EnableLedger(on)
	require.Same(t, o, p.ledger.Load())
	for i := range ledgerBatchCalls {
		require.True(t, p.BufferLedgerEntry(ledgerEntry(fmt.Sprint(i))))
	}
	require.Eventually(t, func() bool { return len(ledgerIDs(hub.pulses())) == ledgerBatchCalls }, 5*time.Second, time.Millisecond)
	require.True(t, p.BufferLedgerEntry(ledgerEntry("last")))
	require.NoError(t, p.Stop())
	ids := ledgerIDs(hub.pulses())
	assert.Len(t, ids, ledgerBatchCalls+1)
	assert.Equal(t, "last", ids[len(ids)-1])
}

// steadyHub takes every pulse, each after a while.
type steadyHub struct {
	limitedHub
	takes time.Duration
}

func (h *steadyHub) SendAnalyticsPulse(ctx context.Context, pulse *pb.AnalyticsPulse, opts ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	select {
	case <-time.After(h.takes):
		return h.limitedHub.SendAnalyticsPulse(ctx, pulse, opts...)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// All batches of the last flush share the timeout of one pulse; what a slow hub
// has not taken by then is logged as lost.
func TestLedgerOutbox_StopWithSlowHub(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	defer func() { log.Logger = before }()
	hub := &steadyHub{takes: 400 * time.Millisecond}
	p, _ := ledgerPlugin(hub)
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.config.TimeoutSeconds = 1
	const batches = 8
	for i := range batches * ledgerBatchCalls {
		require.True(t, p.BufferLedgerEntry(ledgerEntry(fmt.Sprint(i))))
	}
	start := time.Now()
	require.NoError(t, p.Stop())
	assert.Less(t, time.Since(start), 2*time.Second, "all batches would take 3.2 s")
	sent := len(ledgerIDs(hub.pulses()))
	assert.Positive(t, sent)
	assert.Contains(t, logged.String(), fmt.Sprintf(`"ledger_calls":%d,"message":"Analytics pulse stopping`, batches*ledgerBatchCalls-sent))
}

// A call that waits for categories counts in the queue's size, goes out once it
// is released, and has nothing of its content until then.
func TestLedgerOutbox_Hold(t *testing.T) {
	client := &fakeSyncClient{}
	p, o := ledgerPlugin(client)
	entry := ledgerEntry("1")
	entry.Blocks = append(entry.Blocks, capture.Block{LedgerBlock: models.LedgerBlock{Name: "Bash", CategoryID: 92, Source: 1}})
	release, ok := p.HoldLedgerEntry(entry)
	require.True(t, ok)
	again, ok := p.HoldLedgerEntry(ledgerEntry("2"))
	require.True(t, ok)
	waiting := o.bytes
	assert.Positive(t, waiting)
	p.flushLedger(context.Background(), o)
	assert.Empty(t, client.pulses, "nothing to send yet")

	confidence := float32(0.5)
	release([]classify.Placement{{Block: 1, Category: 1000, Source: contextledger.SourceModel, LLMID: 5, Confidence: &confidence}})
	assert.Less(t, o.bytes, waiting)
	again(nil)
	p.flushLedger(context.Background(), o)
	assert.Equal(t, []string{"1", "2"}, ledgerIDs(client.pulses))
	b := client.pulses[0].LedgerCalls[0].Blocks
	assert.Equal(t, []any{"Bash", uint32(1000), uint32(3), uint32(5), float32(0.5)},
		[]any{b[1].Name, b[1].CategoryId, b[1].Source, b[1].GetClassifierLlmId(), b[1].GetConfidence()})
	assert.Zero(t, b[0].CategoryId, "the others keep theirs")
	assert.Zero(t, o.bytes)
	assert.Zero(t, o.held)

	release, ok = p.HoldLedgerEntry(ledgerEntry("3"))
	require.True(t, ok)
	select {
	case <-o.kick:
	default:
	}
	o.mu.Lock()
	o.bytes, o.held = o.bytes+ledgerBatchBytes, o.held+ledgerBatchBytes // as many calls held back
	o.mu.Unlock()
	require.True(t, p.BufferLedgerEntry(ledgerEntry("4")))
	assert.Empty(t, o.kick, "what is held back makes no batch")
	o.mu.Lock()
	o.bytes, o.held = o.bytes-ledgerBatchBytes, o.held-ledgerBatchBytes
	o.mu.Unlock()
	release(nil)
	p.flushLedger(context.Background(), o)
	assert.Zero(t, o.bytes)

	o.maxBytes = 400
	held := 0
	for ; held < 100; held++ {
		if _, ok := p.HoldLedgerEntry(ledgerEntry("x")); !ok {
			break
		}
	}
	assert.Positive(t, held)
	assert.Less(t, held, 100, "what waits is bounded with what is queued")
	assert.False(t, p.BufferLedgerEntry(ledgerEntry("y")) && p.BufferLedgerEntry(ledgerEntry("y")))
	assert.LessOrEqual(t, o.bytes, o.maxBytes)
}
