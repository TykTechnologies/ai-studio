package proxy

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
)

// Span names of the hop's phases (no OTel or GenAI convention covers them).
const (
	// spanRequest names a hop span until a handler knows the operation and
	// adopts it (startProxySpan). A request no handler serves, such as one
	// that fails authentication, keeps it.
	spanRequest  = "aistudio.request"
	spanAuth     = "aistudio.auth"
	spanPreAuth  = "aistudio.plugin.pre_auth"
	spanPostAuth = "aistudio.plugin.post_auth"
	spanFilters  = "aistudio.filters"
)

// Phase span attributes. A phase that failed sets status Error and
// error.type; a policy block is not an error: its status stays Unset and it
// carries aistudio.outcome=blocked and the rule that blocked.
const (
	attrOutcome     = "aistudio.outcome"
	attrBlockReason = "aistudio.block.reason"
	attrFilterCount = "aistudio.filter.count"
	attrErrorType   = "error.type"
	outcomeBlocked  = "blocked"
)

// hopState is the request's hop span, as the request start middleware or
// startProxySpan opened it. Phase spans are its children.
type hopState struct {
	span    trace.Span
	adopted bool // a handler's startProxySpan took it over and ends it
	// linked is set on an edge that keeps its live span (jyx.176): the
	// request's current span is the gateway span, not this one, and stays
	// the parent the upstream sees.
	linked bool

	mu      sync.Mutex
	analyze trace.Span // the running aistudio.analyze span, if any
	// responded is set when a vendor answered this hop (clientSpan.response),
	// so a request refused before the vendor reports no usage.
	responded atomic.Bool
}

type hopStateKey struct{}

func hopFrom(ctx context.Context) *hopState {
	st, _ := ctx.Value(hopStateKey{}).(*hopState)
	return st
}

// openHopSpan opens the span covering one proxy hop, by the one rule for
// every mode:
//   - agent-trace OTel export running and the live span not kept (jyx.32):
//     no live span, since the assembled span is exported under the gateway
//     span id the upstream already sees as its parent; the returned span is
//     the request's current one and st is nil;
//   - an edge that keeps its live span (jyx.176, its own collector): a span
//     with its own id and a link to the gateway span, while the request
//     keeps the gateway span as current, so the upstream's parent stays the
//     id the assembled span is exported under;
//   - otherwise a span that is the request's current span, a child of the
//     caller's trace context.
//
// attrs is only called for a recording span. st describes the live span
// (nil when there is none); the caller puts it on the context.
func openHopSpan(r *http.Request, name string, attrs func() []attribute.KeyValue) (_ *http.Request, _ trace.Span, st *hopState) {
	ctx := r.Context()
	if agenttrace.ExportActive() && agenttrace.From(ctx) != nil {
		if !agenttrace.KeepLiveSpan() {
			return r, trace.SpanFromContext(ctx), nil
		}
		gateway := trace.SpanContextFromContext(ctx)
		_, span := tracing.Tracer().Start(ctx, name,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithLinks(trace.Link{SpanContext: gateway}))
		setHopAttributes(span, attrs)
		return r, span, &hopState{span: span, linked: true}
	}
	// With agent tracing on, the request already carries the gateway span
	// context (beginRequestCapture), itself a child of the caller's.
	if !trace.SpanContextFromContext(ctx).IsValid() {
		ctx = tracing.ExtractIncoming(ctx, r.Header)
	}
	ctx, span := tracing.Tracer().Start(ctx, name, trace.WithSpanKind(trace.SpanKindServer))
	setHopAttributes(span, attrs)
	return r.WithContext(ctx), span, &hopState{span: span}
}

func setHopAttributes(span trace.Span, attrs func() []attribute.KeyValue) {
	if attrs != nil && span.IsRecording() {
		span.SetAttributes(attrs()...)
	}
}

// isHopPath reports whether a request on path is served by a handler that
// calls startProxySpan: the LLM pass-through, the /ai/ and /anthropic/
// bridges and the unified router (unifiedPrefix, "" when it is off).
// limitSending covers the same paths.
func isHopPath(path, unifiedPrefix string) bool {
	return strings.HasPrefix(path, "/llm/") || strings.HasPrefix(path, "/ai/") ||
		strings.HasPrefix(path, "/anthropic/") ||
		(unifiedPrefix != "" && strings.HasPrefix(path, unifiedPrefix))
}

// beginHop runs at the start of every proxy request, before authentication,
// so credential resolution and its hub RPC run in the caller's trace. On a
// hop path it opens the hop span (named spanRequest until a handler adopts
// it); elsewhere it only extracts the inbound trace context. st is nil when
// there is no live, recording hop span.
func beginHop(r *http.Request, unifiedPrefix string) (_ *http.Request, st *hopState) {
	if !isHopPath(r.URL.Path, unifiedPrefix) {
		if !trace.SpanContextFromContext(r.Context()).IsValid() {
			r = r.WithContext(tracing.ExtractIncoming(r.Context(), r.Header))
		}
		return r, nil
	}
	r, span, st := openHopSpan(r, spanRequest, nil)
	if st == nil || !span.IsRecording() {
		return r, nil // nothing to adopt or end: a no-op span (tracing off)
	}
	return r.WithContext(context.WithValue(r.Context(), hopStateKey{}, st)), st
}

// finishHop ends a hop span no handler adopted (a request refused before a
// handler ran, or not found), with the response status.
func finishHop(st *hopState, status int) {
	if st == nil || st.adopted {
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	endProxySpan(st.span, status)
}

// noSpan is the span a phase gets when nothing is recording.
var noSpan = trace.SpanFromContext(context.Background())

// startPhase opens a phase span under the request's live hop span. With no
// live hop span, or one that is not recording, it returns ctx and a no-op
// span.
func startPhase(ctx context.Context, name string) (context.Context, trace.Span) {
	st := hopFrom(ctx)
	if st == nil || !st.span.IsRecording() {
		return ctx, noSpan
	}
	return tracing.Tracer().Start(trace.ContextWithSpan(ctx, st.span), name, trace.WithSpanKind(trace.SpanKindInternal))
}

// endPhaseError ends a phase that failed.
func endPhaseError(span trace.Span, errType string) {
	span.SetStatus(codes.Error, errType)
	span.SetAttributes(attribute.String(attrErrorType, errType))
	span.End()
}

// markBlocked marks a phase that a policy blocked; it does not end it.
func markBlocked(span trace.Span, reason string) {
	if !span.IsRecording() {
		return
	}
	span.SetAttributes(attribute.String(attrOutcome, outcomeBlocked))
	if reason != "" {
		span.SetAttributes(attribute.String(attrBlockReason, reason))
	}
}

// authPhase is the aistudio.auth span of one request: it covers the
// credential middleware, from the pre-auth hooks to the handler it hands the
// request to.
type authPhase struct {
	span    trace.Span
	parent  trace.Span // the request's current span before auth
	sw      *captureStatusWriter
	left    bool // the request reached the handler
	blocked bool // a plugin hook blocked it
}

type authPhaseKey struct{}

// enterAuthPhase opens the auth span. The request it returns runs auth with
// the auth span as its current span, so a hub RPC made while resolving the
// credential is its child. ph is nil when nothing is recording.
func enterAuthPhase(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request, *authPhase) {
	ctx, span := startPhase(r.Context(), spanAuth)
	if !span.IsRecording() {
		return w, r, nil
	}
	ph := &authPhase{span: span, parent: trace.SpanFromContext(r.Context()), sw: &captureStatusWriter{ResponseWriter: w}}
	return ph.sw, r.WithContext(context.WithValue(ctx, authPhaseKey{}, ph)), ph
}

// leaveAuthPhase ends the auth span as the request reaches the handler, and
// gives the handler the writer and current span it had before auth, so the
// later phases are siblings of auth.
func leaveAuthPhase(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request) {
	streamTimingFrom(r.Context()).endAuth(time.Now())
	ph, _ := r.Context().Value(authPhaseKey{}).(*authPhase)
	if ph == nil || ph.left {
		return w, r
	}
	ph.left = true
	ph.span.End()
	if w == ph.sw {
		w = ph.sw.ResponseWriter
	}
	ctx := context.WithValue(r.Context(), authPhaseKey{}, (*authPhase)(nil))
	return w, r.WithContext(trace.ContextWithSpan(ctx, ph.parent))
}

// end ends an auth span the request never left: authentication refused it,
// or a plugin hook blocked it.
func (ph *authPhase) end() {
	if ph == nil || ph.left {
		return
	}
	if ph.blocked {
		ph.span.End()
		return
	}
	endPhaseError(ph.span, authErrorType(ph.sw.status))
}

// authErrorType names why authentication refused a request, from the status
// it answered with.
func authErrorType(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "unauthenticated"
	case status == http.StatusForbidden:
		return "forbidden"
	case status == http.StatusServiceUnavailable:
		return "unavailable"
	case status >= 500:
		return "internal"
	case status == 0:
		return "_OTHER"
	default:
		return strconv.Itoa(status)
	}
}

// runAuthHook runs a pre- or post-auth plugin hook in its own span under the
// auth span. A hook that blocks marks its span and the auth span blocked,
// with reason (the hook point) as the rule. The hook gets r itself: hooks
// may change the request they are given.
func runAuthHook(r *http.Request, name, reason string, hook func() bool) bool {
	ph, _ := r.Context().Value(authPhaseKey{}).(*authPhase)
	if ph == nil {
		return hook()
	}
	_, span := tracing.Tracer().Start(r.Context(), name, trace.WithSpanKind(trace.SpanKindInternal))
	blocked := hook()
	if blocked {
		markBlocked(span, reason)
		markBlocked(ph.span, reason)
		markHopBlocked(r.Context(), reason)
		ph.blocked = true
	}
	span.End()
	return blocked
}

// endFiltersPhase ends the aistudio.filters span: blocked by a filter (its
// name is the rule, never its message), failed, or passed.
func endFiltersPhase(span trace.Span, filters int, err error) {
	if !span.IsRecording() {
		return
	}
	span.SetAttributes(attribute.Int(attrFilterCount, filters))
	if pb := policyBlockOf(err); pb != nil {
		markBlocked(span, pb.Filter)
		span.End()
		return
	}
	if err != nil {
		endPhaseError(span, "filter_error")
		return
	}
	span.End()
}
