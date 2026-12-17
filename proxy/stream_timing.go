package proxy

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
)

// streamTiming carries the per-request streaming latency landmarks (TAS-135
// LP1, stream_landmarks.go) for the OpenTelemetry GenAI metrics and the
// performance analytics. They are taken in the chunk read loop and on the
// writes to the caller, and read in the analytics path
// (analyzeStreamingResponse -> AnalyzeCompletionResponse), which also has the
// token counts. The struct is passed between them on the request context.
//
// Every landmark is Unix nanoseconds in an atomic, 0 while not taken, so the
// analytics goroutine can read it while the stream is still being drained.
//
// On the gateway's own loopback hop (/ai/, /anthropic/ and the Bedrock bridge
// reach the vendor through /llm/call/), the inner hop reads the provider and
// the outer hop writes to the caller: the inner hop's timing links the outer
// one (outer), whose caller landmarks and start are what the caller saw.
type streamTiming struct {
	start time.Time

	// firstChunkAt: the first read off the upstream, whatever it carries
	// (the provider's first byte, aistudio.upstream.time_to_first_byte).
	firstChunkAt atomic.Int64
	// upstreamSentAt: the upstream request is sent; upstreamDoneAt: its
	// response has ended (read to its end, failed or closed). Taken by
	// timedTransport, on every request that carries a timing.
	upstreamSentAt atomic.Int64
	upstreamDoneAt atomic.Int64
	// The provider side: the first upstream event carrying a token, the
	// first carrying an answer token, and the last carrying a token.
	providerFirstToken       atomic.Int64
	providerFirstAnswerToken atomic.Int64
	lastTokenAt              atomic.Int64
	// The caller side: the first write to the caller carrying a token, and
	// an answer token.
	callerFirstToken       atomic.Int64
	callerFirstAnswerToken atomic.Int64

	// streaming: the response is streamed to the caller (a streaming
	// handler serves this hop).
	streaming atomic.Bool
	// The gateway phases of this hop (TAS-135 LP3): credential validation
	// with its pre- and post-auth plugin hooks, request filters and
	// guardrails, request translation, and response filter evaluation
	// (every pass, streamed or buffered). authStart is set while auth runs.
	// responseFiltersInProvider is the part of the response filter time
	// spent while the upstream response was still being read: the read
	// loop waits for it, so it lies inside the provider's sent-to-done
	// window and is taken out of the provider time.
	authStart                                 atomic.Int64
	auth, filters, translate, responseFilters phaseClock
	responseFiltersInProvider                 atomic.Int64
	// heldAtFirstToken and heldAtLastToken are responseFiltersInProvider
	// as it stood at the reads of providerFirstToken and lastTokenAt: the
	// filter time the read loop waited for before each, which delayed the
	// read. The provider TTFT and the generation time leave it out, as the
	// provider time does.
	heldAtFirstToken, heldAtLastToken atomic.Int64
	// doneAt: the hop's handler chain has returned (requestStartMiddleware);
	// done is closed then, for an inner loopback hop's analytics to wait on.
	doneAt   atomic.Int64
	done     chan struct{}
	doneOnce sync.Once

	// outer is the outer hop's timing when this is the inner loopback hop.
	outer *streamTiming
	// loopbackID registers this timing for an inner hop to link (outer hop
	// only); see loopbackKey.
	loopbackOnce sync.Once
	loopbackID   string
}

type streamTimingKey struct{}

func newStreamTiming(start time.Time) *streamTiming {
	return &streamTiming{start: start, done: make(chan struct{})}
}

// phaseClock is the time one gateway phase took on a hop, summed over its
// runs (a failover attempt may translate again); ran says it ran at all.
type phaseClock struct {
	ns  atomic.Int64
	ran atomic.Bool
}

func (c *phaseClock) add(d time.Duration) {
	c.ns.Add(int64(d))
	c.ran.Store(true)
}

// timePhase adds the time since start to phase c of t (one of its
// phaseClocks, picked by phase). nil t records nothing.
func (t *streamTiming) timePhase(phase func(*streamTiming) *phaseClock, start time.Time) {
	if t == nil {
		return
	}
	phase(t).add(time.Since(start))
}

func phaseAuth(t *streamTiming) *phaseClock            { return &t.auth }
func phaseFilters(t *streamTiming) *phaseClock         { return &t.filters }
func phaseTranslate(t *streamTiming) *phaseClock       { return &t.translate }
func phaseResponseFilters(t *streamTiming) *phaseClock { return &t.responseFilters }

// endResponseFilters adds a response filter evaluation that started at start
// and ends now. Use it deferred.
func (t *streamTiming) endResponseFilters(start time.Time) {
	if t == nil {
		return
	}
	d := time.Since(start)
	t.responseFilters.add(d)
	if t.upstreamSentAt.Load() != 0 && t.upstreamDoneAt.Load() == 0 {
		t.responseFiltersInProvider.Add(int64(d))
	}
}

// markStreaming records that this hop streams its response to the caller.
func (t *streamTiming) markStreaming() {
	if t != nil {
		t.streaming.Store(true)
	}
}

// beginAuth and endAuth bracket credential validation and its plugin hooks
// (the aistudio.auth span's extent, timed whether or not it records).
func (t *streamTiming) beginAuth(at time.Time) {
	if t != nil {
		t.authStart.Store(at.UnixNano())
	}
}

func (t *streamTiming) endAuth(at time.Time) {
	if t == nil {
		return
	}
	if ns := t.authStart.Swap(0); ns != 0 {
		t.auth.add(at.Sub(time.Unix(0, ns)))
	}
}

// finish records that the hop's handler chain has returned: it releases
// the hop's loopback registration and wakes an inner hop waiting on it.
func (t *streamTiming) finish(at time.Time) {
	if t == nil {
		return
	}
	t.releaseLoopback()
	t.doneOnce.Do(func() {
		t.doneAt.Store(at.UnixNano())
		close(t.done)
	})
}

// loopbackOuterWait bounds how long an inner loopback hop's analytics wait
// for the outer hop to finish writing to the caller (waitOuter).
var loopbackOuterWait = 10 * time.Second

// waitOuter waits, at most loopbackOuterWait, for the outer hop of an inner
// loopback hop to finish. The inner hop's analysis can run before the outer
// hop has written to the caller (tool calls relayed after the driver
// returns, a very short stream), and the record needs the caller's
// landmarks. Run it in the analysis goroutine only.
func (t *streamTiming) waitOuter() {
	if t == nil || t.outer == nil || t.outer.done == nil {
		return
	}
	timer := time.NewTimer(loopbackOuterWait)
	defer timer.Stop()
	select {
	case <-t.outer.done:
	case <-timer.C:
	}
}

// streamTimingOn is the timing a streaming handler records on: one already
// on ctx, started when an earlier stage received the request, or a new one
// started at start.
func streamTimingOn(ctx context.Context, start time.Time) *streamTiming {
	if t := streamTimingFrom(ctx); t != nil {
		return t
	}
	return newStreamTiming(start)
}

func withStreamTiming(ctx context.Context, t *streamTiming) context.Context {
	return context.WithValue(ctx, streamTimingKey{}, t)
}

// streamTimingFrom returns the timing carried on ctx, or nil. Every request
// on a proxy hop path carries one (requestStartMiddleware), streaming or not.
func streamTimingFrom(ctx context.Context) *streamTiming {
	t, _ := ctx.Value(streamTimingKey{}).(*streamTiming)
	return t
}

// markFirstChunk records the arrival of the first streamed chunk. Subsequent
// calls are ignored, so it is safe to call unconditionally inside the read loop.
func (t *streamTiming) markFirstChunk(at time.Time) {
	if t == nil {
		return
	}
	t.firstChunkAt.CompareAndSwap(0, at.UnixNano())
}

// markUpstreamSent records that the upstream request is being sent. A
// failover attempt within one hop sends again; the latest send counts.
func (t *streamTiming) markUpstreamSent(at time.Time) {
	if t == nil {
		return
	}
	t.upstreamSentAt.Store(at.UnixNano())
	t.upstreamDoneAt.Store(0)
}

// markUpstreamDone records the end of the upstream response (of the latest
// send).
func (t *streamTiming) markUpstreamDone(at time.Time) {
	if t == nil {
		return
	}
	t.upstreamDoneAt.CompareAndSwap(0, at.UnixNano())
}

// markProvider records the provider landmarks for an upstream read (or
// event run) carrying k at time at.
func (t *streamTiming) markProvider(k tokenMask, at time.Time) {
	if t == nil || k == 0 {
		return
	}
	ns := at.UnixNano()
	// Each hold is stored before its landmark, so a reader that sees the
	// landmark sees its hold. One read loop marks the provider side.
	held := t.responseFiltersInProvider.Load()
	if t.providerFirstToken.Load() == 0 {
		t.heldAtFirstToken.Store(held)
		t.providerFirstToken.Store(ns)
	}
	if k&tokAnswer != 0 {
		t.providerFirstAnswerToken.CompareAndSwap(0, ns)
	}
	t.heldAtLastToken.Store(held)
	t.lastTokenAt.Store(ns)
}

// markCaller records the caller landmarks for a write carrying k that has
// gone out at time at.
func (t *streamTiming) markCaller(k tokenMask, at time.Time) {
	if t == nil || k == 0 {
		return
	}
	ns := at.UnixNano()
	t.callerFirstToken.CompareAndSwap(0, ns)
	if k&tokAnswer != 0 {
		t.callerFirstAnswerToken.CompareAndSwap(0, ns)
	}
}

// callerDone reports that both caller landmarks are taken, so the caller's
// writes need no more reading.
func (t *streamTiming) callerDone() bool {
	return t == nil || t.callerFirstAnswerToken.Load() != 0
}

// timeToFirstToken reports the latency from request start to the first chunk.
// ok is false when no chunk ever arrived.
func (t *streamTiming) timeToFirstToken() (time.Duration, bool) {
	if t == nil {
		return 0, false
	}
	ns := t.firstChunkAt.Load()
	if ns == 0 {
		return 0, false
	}
	return time.Unix(0, ns).Sub(t.start), true
}

// streamLandmarkTimes is a snapshot of one request's landmarks, the caller
// side taken from the outer hop when there is one. A zero time was not
// measured.
type streamLandmarkTimes struct {
	// Start is when the gateway received the request (the outer hop's
	// start on the loopback).
	Start                    time.Time
	UpstreamSentAt           time.Time
	UpstreamDoneAt           time.Time
	ProviderFirstByte        time.Time
	ProviderFirstToken       time.Time
	ProviderFirstAnswerToken time.Time
	CallerFirstToken         time.Time
	CallerFirstAnswerToken   time.Time
	LastTokenAt              time.Time
	// The response filter time the upstream read loop waited for: before
	// the provider's first token, before its last token, and in all while
	// the upstream response was read (gateway time inside the provider's
	// sent-to-done window).
	HeldBeforeFirstToken time.Duration
	HeldBeforeLastToken  time.Duration
	HeldInProvider       time.Duration
}

// landmarks returns the request's landmarks; nil timing gives none.
func (t *streamTiming) landmarks() streamLandmarkTimes {
	if t == nil {
		return streamLandmarkTimes{}
	}
	at := func(v *atomic.Int64) time.Time {
		if ns := v.Load(); ns != 0 {
			return time.Unix(0, ns)
		}
		return time.Time{}
	}
	caller := t
	if t.outer != nil {
		caller = t.outer
	}
	return streamLandmarkTimes{
		Start:                    caller.start,
		UpstreamSentAt:           at(&t.upstreamSentAt),
		UpstreamDoneAt:           at(&t.upstreamDoneAt),
		ProviderFirstByte:        at(&t.firstChunkAt),
		ProviderFirstToken:       at(&t.providerFirstToken),
		ProviderFirstAnswerToken: at(&t.providerFirstAnswerToken),
		CallerFirstToken:         at(&caller.callerFirstToken),
		CallerFirstAnswerToken:   at(&caller.callerFirstAnswerToken),
		LastTokenAt:              at(&t.lastTokenAt),
		HeldBeforeFirstToken:     time.Duration(t.heldAtFirstToken.Load()),
		HeldBeforeLastToken:      time.Duration(t.heldAtLastToken.Load()),
		HeldInProvider:           time.Duration(t.responseFiltersInProvider.Load()),
	}
}

// hdrInternalStreamTiming names the outer hop's timing to the inner hop of
// the gateway's own loopback. It is trusted only with the hop token
// (IsInternalHop) and never leaves for a vendor (stripLoopbackMarkers).
const hdrInternalStreamTiming = "X-Tyk-Internal-Stream-Timing"

// loopbackTimings holds the outer hops' timings by loopback key while their
// requests run, for their inner hops to link. Both hops run in this process.
var (
	loopbackTimings   sync.Map // string -> *streamTiming
	loopbackTimingSeq atomic.Uint64
)

// loopbackKey registers t for its inner hops and returns its key. The outer
// hop releases it when it returns (releaseLoopback).
func (t *streamTiming) loopbackKey() string {
	t.loopbackOnce.Do(func() {
		t.loopbackID = strconv.FormatUint(loopbackTimingSeq.Add(1), 36)
		loopbackTimings.Store(t.loopbackID, t)
	})
	return t.loopbackID
}

// releaseLoopback forgets t's registration, if any.
func (t *streamTiming) releaseLoopback() {
	if t == nil {
		return
	}
	t.loopbackOnce.Do(func() {}) // no registration from now on
	if t.loopbackID != "" {
		loopbackTimings.Delete(t.loopbackID)
	}
}

// setLoopbackStreamTiming names the outer hop's timing, if it has one, on
// a loopback request.
func setLoopbackStreamTiming(req *http.Request) {
	req.Header.Del(hdrInternalStreamTiming)
	if t := streamTimingFrom(req.Context()); t != nil {
		req.Header.Set(hdrInternalStreamTiming, t.loopbackKey())
	}
}

// linkOuterTiming links t, an inner hop's timing, to the outer hop's named
// in r, when r is the gateway's own loopback hop.
func linkOuterTiming(r *http.Request, t *streamTiming) {
	key := r.Header.Get(hdrInternalStreamTiming)
	if t == nil || key == "" || !IsInternalHop(r) {
		return
	}
	if outer, ok := loopbackTimings.Load(key); ok {
		t.outer = outer.(*streamTiming)
	}
}

// observeLandmarkMetrics records a request's landmark metrics once its
// handler is done (TAS-135 LP5): the provider's share
// (gen_ai.client.inference.duration, every request whose upstream call was
// made), the provider's first chunk (gen_ai.client.inference.time_to_first_chunk,
// streams), and, unless an outer hop owns the caller (observeCallerMetrics),
// the caller's first token and first answer token. A landmark that was not
// taken records nothing, never zero.
func observeLandmarkMetrics(ctx context.Context, vendor, model string, t *streamTiming, status int) {
	if t == nil {
		return
	}
	lm := t.landmarks()
	if !lm.UpstreamSentAt.IsZero() {
		if !lm.UpstreamDoneAt.IsZero() {
			metrics.ObserveProviderDuration(ctx, vendor, model, lm.UpstreamDoneAt.Sub(lm.UpstreamSentAt).Seconds(), status)
		}
		if !lm.ProviderFirstToken.IsZero() {
			metrics.ObserveProviderTimeToFirstChunk(ctx, vendor, model, lm.ProviderFirstToken.Sub(lm.UpstreamSentAt).Seconds())
		}
	}
	if t.outer == nil {
		observeCallerMetrics(ctx, vendor, model, t)
	}
}

// observeCallerMetrics records the caller's first token
// (gen_ai.server.time_to_first_token) and first answer token, from the
// request's start. The hop that writes to the caller records them: the
// handler itself, or the outer hop of the gateway's own loopback.
func observeCallerMetrics(ctx context.Context, vendor, model string, t *streamTiming) {
	if t == nil {
		return
	}
	if ns := t.callerFirstToken.Load(); ns != 0 {
		metrics.ObserveTimeToFirstToken(ctx, vendor, model, time.Unix(0, ns).Sub(t.start).Seconds())
	}
	if ns := t.callerFirstAnswerToken.Load(); ns != 0 {
		metrics.ObserveTimeToFirstAnswerToken(ctx, vendor, model, time.Unix(0, ns).Sub(t.start).Seconds())
	}
}
