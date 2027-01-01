package proxy

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// streamEnd is why a vendor's answer ended. It is recorded (span attribute
// attrStreamEnd, log field stream_end) apart from the HTTP status, which the
// client often has before the answer ends.
type streamEnd string

const (
	streamCompleted   streamEnd = "completed"
	streamIdled       streamEnd = "idle_limit"   // the vendor sent nothing for too long
	streamTooLong     streamEnd = "max_duration" // the stream did not end in time
	streamTimedOut    streamEnd = "timeout"      // another gateway limit: the request's, or the outer hop's
	streamTooLarge    streamEnd = "max_size"     // more than the gateway can hold (Config.MaxResponseBytes)
	streamVendorBroke streamEnd = "vendor_broke" // the connection broke, or closed before the end marker
	streamClientLeft  streamEnd = "client_left"
)

const attrStreamEnd = "aistudio.stream.end"

// cutOff reports an answer that is not whole through no doing of the client.
func (e streamEnd) cutOff() bool {
	return e.timedOut() || e == streamTooLarge || e == streamVendorBroke
}

// timedOut reports that one of the gateway's time limits ended the answer.
func (e streamEnd) timedOut() bool {
	return e == streamIdled || e == streamTooLong || e == streamTimedOut
}

// logStatus is the proxy log's status for an answer that was cut off. One that
// is too large is no failure of the vendor: a load balancer's plugin must not
// count it as one, and asking again gets the same.
func (e streamEnd) logStatus() int {
	switch {
	case e.timedOut():
		return http.StatusGatewayTimeout
	case e == streamTooLarge:
		return http.StatusBadRequest
	}
	return http.StatusBadGateway
}

// cutReason is the usage estimate's reason for a stream that ended so.
func (e streamEnd) cutReason() streamCut {
	switch {
	case e.timedOut():
		return cutTimeout
	case e == streamClientLeft:
		return cutClientGone
	case e == streamTooLarge:
		return cutTooLarge
	}
	return cutUpstreamError
}

// limitPassed reports that r is over because a gateway limit passed: a
// deadline on r itself, or the outer hop's, which arrives as a hang-up.
func limitPassed(r *http.Request) bool {
	return errors.Is(r.Context().Err(), context.DeadlineExceeded) || IsInternalHop(r) && outerDeadlinePassed(r)
}

// failedStreamEnd is why a vendor call ended whose send or read failed with err.
func failedStreamEnd(r *http.Request, err error) streamEnd {
	var limit *streamLimitError
	switch {
	case errors.As(err, &limit):
		return limit.end
	case upstreamTransportStatus(err) == http.StatusGatewayTimeout, r.Context().Err() != nil && limitPassed(r):
		return streamTimedOut
	case r.Context().Err() != nil:
		return streamClientLeft
	}
	return streamVendorBroke
}

// goneStreamEnd is why a stream ended whose client is no longer there. Ask when
// that shows, not after the checks that follow.
func goneStreamEnd(r *http.Request) streamEnd {
	if limitPassed(r) {
		return streamTimedOut
	}
	return streamClientLeft
}

// noteStreamEnd records why the vendor's answer to r ended.
func noteStreamEnd(r *http.Request, vendor string, end streamEnd) {
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String(attrStreamEnd, string(end)))
	if !end.cutOff() {
		return
	}
	log.Warn().Ctx(r.Context()).Str("vendor", vendor).Str("stream_end", string(end)).Msg("The vendor's answer was cut off")
}

// hdrInternalStreamEnd names, on the gateway's own loopback hop, the hopEnd
// through which the inner hop tells the outer one that its answer is cut off.
// The two hops are one process, so the reason itself never travels, and the
// connection can break as it does for any client. It is trusted only with the
// hop token and never leaves for a vendor (stripLoopbackMarkers).
const hdrInternalStreamEnd = "X-Tyk-Internal-Stream-End"

// hopEnd is why the answer of one loopback request was cut off, if it was.
type hopEnd struct {
	// buffered: the outer hop's client waits for the whole answer (limitStream).
	buffered  bool
	attempt   *streamAttempt             // the outer hop's, nil if that is no streamed bridge
	end       atomic.Value               // streamEnd
	cancelled atomic.Int64               // when the inner hop's request was cancelled, in Unix nanoseconds
	served    atomic.Pointer[llmAttempt] // slug and model, when a budget changed the model
}

func (h *hopEnd) get() streamEnd {
	if h == nil {
		return ""
	}
	end, _ := h.end.Load().(streamEnd)
	return end
}

var (
	hopEnds   sync.Map // string -> *hopEnd
	hopEndSeq atomic.Uint64
)

// setLoopbackStreamEnd names a new hopEnd on a loopback request. Call done
// once the request has its response: the inner hop has taken it by then.
func setLoopbackStreamEnd(req *http.Request) (hop *hopEnd, done func()) {
	relay := loopbackRelayFrom(req.Context())
	hop = &hopEnd{}
	if relay != nil {
		hop.buffered, hop.attempt = relay.buffered, relay.attempt
	}
	key := strconv.FormatUint(hopEndSeq.Add(1), 36)
	hopEnds.Store(key, hop)
	req.Header.Set(hdrInternalStreamEnd, key)
	return hop, func() { hopEnds.Delete(key) }
}

type hopEndKey struct{}

// withHopEnd puts the hopEnd an inner hop's request names on its context.
func withHopEnd(r *http.Request) *http.Request {
	key := r.Header.Get(hdrInternalStreamEnd)
	if key == "" || !IsInternalHop(r) {
		return r
	}
	v, ok := hopEnds.Load(key)
	if !ok {
		return r
	}
	hop := v.(*hopEnd)
	context.AfterFunc(r.Context(), func() { hop.cancelled.CompareAndSwap(0, time.Now().UnixNano()) })
	return r.WithContext(context.WithValue(r.Context(), hopEndKey{}, hop))
}

// tellServedModel tells the outer hop, if there is one, which model r gets
// instead of the one it asked for. Call it before the answer begins.
func tellServedModel(r *http.Request, model string) {
	if hop, _ := r.Context().Value(hopEndKey{}).(*hopEnd); hop != nil {
		hop.served.Store(&llmAttempt{slug: llmSlugOf(r), model: model})
	}
}

// tellOuterHop tells the outer hop, if there is one, that the answer to r is
// cut off. Call it before the answer ends.
func tellOuterHop(r *http.Request, end streamEnd) {
	if hop, _ := r.Context().Value(hopEndKey{}).(*hopEnd); hop != nil && end.cutOff() {
		hop.end.Store(end)
	}
}
