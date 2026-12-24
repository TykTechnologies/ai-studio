package proxy

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	ledgercapture "github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
)

// A bridge (/ai/, /anthropic/, /v1) translates a call and sends it to the
// gateway's own /llm/call/. The context ledger needs both hops: the bridge has
// the bodies in the format the caller speaks, the inner hop the vendor's tokens.
// Both run in this process and meet in a ledgerHop.

// hdrInternalLedger names the ledgerHop of a loopback request. It is trusted
// only with the hop token (IsInternalHop) and never leaves for a vendor
// (stripLoopbackMarkers).
const hdrInternalLedger = "X-Tyk-Internal-Ledger"

// ledgerHop joins one loopback request's two halves, in whichever order they
// come, once. Only the two requests hold it: a hop that fails, or a caller that
// leaves, takes it with it.
type ledgerHop struct {
	mu     sync.Mutex
	answer *ledgerAnswer
	record func(ledgerAnswer)
}

// answered is the inner hop's half.
func (h *ledgerHop) answered(a ledgerAnswer) {
	h.mu.Lock()
	h.answer = &a
	h.mu.Unlock()
	h.join()
}

// served is the bridge's half: record takes the answer the caller got.
func (h *ledgerHop) served(record func(ledgerAnswer)) {
	h.mu.Lock()
	h.record = record
	h.mu.Unlock()
	h.join()
}

func (h *ledgerHop) join() {
	h.mu.Lock()
	answer, record := h.answer, h.record
	if answer == nil || record == nil {
		h.mu.Unlock()
		return
	}
	h.answer, h.record = nil, nil
	h.mu.Unlock()
	record(*answer)
}

// ledgerHops has the hops on their way to the inner handler.
var (
	ledgerHops   sync.Map // string -> *ledgerHop
	ledgerHopSeq atomic.Uint64
)

// setLoopbackLedger names a new ledgerHop on a loopback request while the ledger
// is on, else it returns nil. Call done once the request has its response.
func setLoopbackLedger(req *http.Request) (hop *ledgerHop, done func()) {
	req.Header.Del(hdrInternalLedger)
	if !ledgercapture.Installed().On() {
		return nil, func() {}
	}
	hop = &ledgerHop{}
	key := strconv.FormatUint(ledgerHopSeq.Add(1), 36)
	ledgerHops.Store(key, hop)
	req.Header.Set(hdrInternalLedger, key)
	return hop, func() { ledgerHops.Delete(key) }
}

type ledgerHopKey struct{}

// withLedgerHop puts the ledgerHop an inner hop's request names on its context.
func withLedgerHop(r *http.Request) *http.Request {
	hop, ok := ledgerHops.Load(r.Header.Get(hdrInternalLedger))
	if !ok {
		return withoutLedger(r)
	}
	return r.WithContext(context.WithValue(r.Context(), ledgerHopKey{}, hop))
}

func ledgerHopFrom(ctx context.Context) *ledgerHop {
	hop, _ := ctx.Value(ledgerHopKey{}).(*ledgerHop)
	return hop
}

// recordBridgedLedgerCall records a call that a bridge answered from the hop of
// relay. The bodies are the caller's, in format.
func recordBridgedLedgerCall(r *http.Request, format string, relay *loopbackRelay, reqBody, respBody []byte) {
	if hop := relay.ledgerHop(); hop != nil {
		hop.served(func(a ledgerAnswer) { queueLedgerCall(r, format, a, reqBody, respBody) })
	}
}

// maxLedgerStream bounds what ledgerTee keeps: a longer answer is too large for
// the recorder.
const maxLedgerStream = 16 << 20

// ledgerTee keeps a copy of the stream a bridge writes, for the ledger.
type ledgerTee struct {
	http.ResponseWriter
	body []byte
}

// teeForLedger returns w, and the copy of what is written to it when the ledger
// records r's session (else nil).
func teeForLedger(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *ledgerTee) {
	if id := authidentity.From(r.Context()); id == nil || id.SessionID == "" || !ledgercapture.Installed().On() {
		return w, nil
	}
	tee := &ledgerTee{ResponseWriter: w}
	return tee, tee
}

func (t *ledgerTee) Write(b []byte) (int, error) {
	n, err := t.ResponseWriter.Write(b)
	if len(t.body) <= maxLedgerStream {
		t.body = append(t.body, b[:n]...)
	}
	return n, err
}

func (t *ledgerTee) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (t *ledgerTee) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// written is the copy so far.
func (t *ledgerTee) written() []byte {
	if t == nil {
		return nil
	}
	return t.body
}
