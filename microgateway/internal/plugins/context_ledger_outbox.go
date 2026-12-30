package plugins

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/wire"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

const (
	ledgerFlushInterval = 10 * time.Second
	ledgerBatchCalls    = 1000    // per pulse
	ledgerBatchBytes    = 4 << 20 // per pulse
	// ledgerQueueBytes bounds what waits for a control plane, about 1 KB a
	// call. It is in memory, as the analytics backlog is.
	ledgerQueueBytes = 64 << 20
	// ledgerFullLogEvery is how often a full queue is logged.
	ledgerFullLogEvery = time.Minute
)

// ledgerOutbox holds the context ledger's calls between requests and their
// pulses. It is apart from the analytics buffers and their backlog, so that
// ledger rows never push usage records out or hold them up, and it lets usage
// that waits go first. When it is full it takes no more calls and keeps the ones
// it has: the recorder then builds no later call on one that was refused.
type ledgerOutbox struct {
	on       func() bool // whether the hub has the ledger on
	kick     chan struct{}
	flushMu  sync.Mutex // one flush at a time (the loop, or Stop)
	maxBytes int64

	mu    sync.Mutex
	queue []ledgerItem // oldest first
	bytes int64        // of the queue and of the calls held back from it
	held  int64        // the part of bytes that is held back
	// The first pending calls of the queue were sent as the batch seq and not
	// acknowledged. The batch is sent again as it was, since the hub stores a
	// batch once by its number.
	pending int
	seq     uint64

	refused    int // calls not taken since loggedFull
	loggedFull time.Time
}

// ledgerItem is a serialized pb.LedgerCallProto.
type ledgerItem struct {
	msg []byte
	at  time.Time
}

// EnableLedger starts sending context ledger rows from this edge while on
// reports true; what is queued when it no longer does is discarded. Calling it
// again does nothing.
func (p *AnalyticsPulsePlugin) EnableLedger(on func() bool) {
	o := &ledgerOutbox{on: on, kick: make(chan struct{}, 1), maxBytes: ledgerQueueBytes}
	if p.ledger.CompareAndSwap(nil, o) {
		go p.runLedger(o)
	}
}

// BufferLedgerEntry queues a call's ledger rows for the next ledger pulse,
// without the content they stand for. It never blocks, and returns false when
// it did not take the call.
func (p *AnalyticsPulsePlugin) BufferLedgerEntry(e *capture.Entry) bool {
	o, msg := p.ledgerMessage(e)
	if msg == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.reserve(int64(len(msg))) {
		return false
	}
	o.push(msg)
	return true
}

// HoldLedgerEntry takes a call's rows as BufferLedgerEntry does, but queues them
// only when release is called, with the categories found since. Until then they
// count twice in the queue's size, for what waits with them.
func (p *AnalyticsPulsePlugin) HoldLedgerEntry(e *capture.Entry) (release func([]classify.Placement), ok bool) {
	o, msg := p.ledgerMessage(e)
	if msg == nil {
		return nil, false
	}
	held := 2 * int64(len(msg))
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.reserve(held) {
		return nil, false
	}
	o.held += held
	return func(placements []classify.Placement) {
		msg := place(msg, placements)
		o.mu.Lock()
		defer o.mu.Unlock()
		o.bytes += int64(len(msg)) - held
		o.held -= held
		o.push(msg)
	}, true
}

// ledgerMessage is a call's serialized rows, nil when they can't be sent.
func (p *AnalyticsPulsePlugin) ledgerMessage(e *capture.Entry) (*ledgerOutbox, []byte) {
	o := p.ledger.Load()
	if o == nil {
		return nil, nil
	}
	blocks := make([]*models.LedgerBlock, len(e.Blocks))
	for i := range e.Blocks {
		blocks[i] = &e.Blocks[i].LedgerBlock
	}
	msg, err := proto.Marshal(wire.ToProto(&models.LedgerCallRows{Call: &e.Call, Blocks: blocks, Tools: e.Tools, Files: e.Files, AgentType: e.AgentType, SpanID: e.SpanID, IntegrityCaller: e.IntegrityCaller}))
	if err != nil {
		log.Error().Err(err).Str("request_id", e.Call.RequestID).Msg("Context ledger: a call's rows could not be serialized")
		return nil, nil
	}
	return o, msg
}

// place is a serialized call with these categories in its rows.
func place(msg []byte, placements []classify.Placement) []byte {
	if len(placements) == 0 {
		return msg
	}
	call := &pb.LedgerCallProto{}
	if proto.Unmarshal(msg, call) != nil { // this process marshalled it
		return msg
	}
	for _, p := range placements {
		b := call.Blocks[p.Block]
		b.CategoryId, b.Source, b.Confidence = uint32(p.Category), uint32(p.Source), p.Confidence
		if p.LLMID != 0 {
			id := uint32(p.LLMID)
			b.ClassifierLlmId = &id
		}
	}
	out, err := proto.Marshal(call)
	if err != nil {
		return msg
	}
	return out
}

// reserve counts size bytes as queued, or returns false when they do not fit.
// The caller holds mu.
func (o *ledgerOutbox) reserve(size int64) bool {
	if o.bytes+size > o.maxBytes {
		if o.refused++; time.Since(o.loggedFull) >= ledgerFullLogEvery {
			log.Warn().Int("ledger_calls", o.refused).Int64("queued_bytes", o.bytes).
				Msg("Context ledger rows discarded: the queue for the control plane is full. Usage records are not affected")
			o.refused, o.loggedFull = 0, time.Now()
		}
		return false
	}
	o.bytes += size
	return true
}

// push queues a call whose bytes are counted. The caller holds mu.
func (o *ledgerOutbox) push(msg []byte) {
	o.queue = append(o.queue, ledgerItem{msg, time.Now()})
	// While a batch is pending the loop is sending it, and goes on with the rest,
	// or the hub did not take it: then the timer brings the next attempt.
	if o.pending == 0 && (len(o.queue) >= ledgerBatchCalls || o.bytes-o.held >= ledgerBatchBytes) {
		select {
		case o.kick <- struct{}{}:
		default:
		}
	}
}

func (p *AnalyticsPulsePlugin) runLedger(o *ledgerOutbox) {
	t := time.NewTicker(ledgerFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-t.C:
		case <-o.kick:
		}
		p.flushLedger(p.ctx, o)
	}
}

// usageWaiting reports whether usage records wait because sending them failed.
// Usage that is buffered, in flight or being sent in parts on a healthy
// connection does not count: there may always be some.
func (p *AnalyticsPulsePlugin) usageWaiting() bool {
	p.bufferMutex.RLock()
	defer p.bufferMutex.RUnlock()
	return p.held != nil && p.lastError != nil || len(p.backlog) > 0 || p.sending.Load() && p.attemptFailed.Load()
}

// flushLedger sends what is queued, batch after batch, until one is not
// delivered or usage records wait. The batch then stays at the front for the
// next flush.
func (p *AnalyticsPulsePlugin) flushLedger(ctx context.Context, o *ledgerOutbox) {
	o.flushMu.Lock()
	defer o.flushMu.Unlock()
	for {
		if !o.on() {
			o.discardAll()
			return
		}
		if p.usageWaiting() {
			return
		}
		pulse := p.nextLedgerPulse(o)
		if pulse == nil {
			return
		}
		resp, err := p.sendLedger(ctx, pulse)
		switch n := len(pulse.LedgerCalls); {
		case err != nil && isMessageTooLarge(err) && n > 1:
			// A batch refused for its size was never stored under its number,
			// so its older half can keep it.
			o.mu.Lock()
			o.pending = n / 2
			o.mu.Unlock()
		case err != nil && isMessageTooLarge(err):
			o.discard(1)
			log.Error().Err(err).Msg("Context ledger: one call's rows are larger than the control plane accepts; they are dropped")
		case err != nil:
			log.Warn().Err(err).Int("ledger_calls", n).Msg("Context ledger rows not delivered; kept for the next flush")
			return
		default:
			if resp.Success {
				o.drop(n)
			} else {
				o.discard(n)
				log.Error().Str("message", resp.Message).Int("ledger_calls", n).Msg("Context ledger rows rejected by the control plane")
			}
		}
	}
}

// sendLedger makes one attempt; the next flush is the next. It does not go
// through sendWithRetry, whose failures change how usage records are kept.
func (p *AnalyticsPulsePlugin) sendLedger(ctx context.Context, pulse *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
	client := p.clients.GetGRPCClient()
	if client == nil {
		return nil, errNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.config.TimeoutSeconds)*time.Second)
	defer cancel()
	return client.SendAnalyticsPulse(ctx, pulse)
}

// nextLedgerPulse is the batch that was not acknowledged, or a new one of the
// oldest calls; nil when none wait.
func (p *AnalyticsPulsePlugin) nextLedgerPulse(o *ledgerOutbox) *pb.AnalyticsPulse {
	if hours := p.config.EdgeRetentionHours; hours > 0 {
		o.expire(time.Now().Add(-time.Duration(hours) * time.Hour))
	}
	o.mu.Lock()
	if o.pending == 0 {
		size := 0
		for _, it := range o.queue {
			if size += len(it.msg); o.pending > 0 && (o.pending == ledgerBatchCalls || size > ledgerBatchBytes) {
				break
			}
			o.pending++
		}
		if o.pending == 0 {
			o.mu.Unlock()
			return nil
		}
		o.seq = p.nextSequence()
	}
	batch, seq := o.queue[:o.pending:o.pending], o.seq
	o.mu.Unlock()

	now := timestamppb.Now()
	pulse := &pb.AnalyticsPulse{
		EdgeId: p.edgeID, EdgeNamespace: p.edgeNamespace, PulseTimestamp: now, DataFrom: now, DataTo: now,
		SequenceNumber: seq, BootId: p.bootID, TotalRecords: uint32(len(batch)),
		LedgerCalls: make([]*pb.LedgerCallProto, len(batch)),
	}
	for i, it := range batch {
		pulse.LedgerCalls[i] = &pb.LedgerCallProto{}
		_ = proto.Unmarshal(it.msg, pulse.LedgerCalls[i]) // this process marshalled it
	}
	return pulse
}

// drop removes the n oldest calls, which are the pending batch or all of it
// that is left.
func (o *ledgerOutbox) drop(n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, it := range o.queue[:n] {
		o.bytes -= int64(len(it.msg))
	}
	clear(o.queue[:n])
	o.queue, o.pending = o.queue[n:], 0
}

// discard drops the n oldest calls undelivered.
func (o *ledgerOutbox) discard(n int) {
	o.drop(n)
	for range n {
		metrics.RecordLedgerCall("not_delivered")
	}
}

func (o *ledgerOutbox) discardAll() {
	o.mu.Lock()
	n := len(o.queue)
	o.mu.Unlock()
	o.discard(n)
}

// expire drops the calls the hub may no longer recognise as sent before: a
// pending batch as a whole, once its newest call is older than cutoff.
func (o *ledgerOutbox) expire(cutoff time.Time) {
	o.mu.Lock()
	n := o.pending
	if n == 0 || o.queue[n-1].at.Before(cutoff) {
		for n < len(o.queue) && o.queue[n].at.Before(cutoff) {
			n++
		}
	} else {
		n = 0
	}
	o.mu.Unlock()
	if n > 0 {
		o.discard(n)
		log.Warn().Int("ledger_calls", n).Msg("Context ledger rows discarded: no control plane took them within edge_retention_hours")
	}
}

// stopLedger makes one last attempt to send what is queued, all of it within the
// timeout of one pulse: a slow control plane does not hold up the shutdown. What
// is left after it is lost with the process.
func (p *AnalyticsPulsePlugin) stopLedger() {
	o := p.ledger.Load()
	if o == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(p.config.TimeoutSeconds)*time.Second)
	defer cancel()
	p.flushLedger(ctx, o)
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.queue) > 0 {
		log.Warn().Int("ledger_calls", len(o.queue)).Msg("Analytics pulse stopping with context ledger rows no control plane took: they are lost")
	}
}
