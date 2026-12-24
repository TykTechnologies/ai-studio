package proxy

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
)

// Span names and attributes of the hop's later phases (part 2). The upstream
// call is named by the GenAI client convention, "{operation} {model}", like
// the hop span.
const (
	spanTranslate = "aistudio.translate"
	spanAnalyze   = "aistudio.analyze"

	// attrUpstreamTTFB is the time from the client span's start to the first
	// response body byte, in seconds.
	attrUpstreamTTFB      = "aistudio.upstream.time_to_first_byte"
	attrTranslateSource   = "aistudio.translate.source"
	attrTranslateTarget   = "aistudio.translate.target"
	errTypeNotSent        = "not_sent"
	errTypeInvalidRequest = "invalid_request"

	translateFromOpenAI    = "openai"
	translateFromAnthropic = "anthropic"
)

// clientSpan is the CLIENT span of one vendor call. The call site opens it
// (startClientSpan) before the trace context is injected; timedTransport
// takes it over when the request is sent and ends it at the end of the
// response body. A call site whose request never reached the transport ends
// it with abandon.
type clientSpan struct {
	span  trace.Span
	hop   *hopState
	start time.Time
	sent  atomic.Bool // timedTransport took it over
	once  sync.Once
}

type clientSpanKey struct{}

func clientSpanFrom(ctx context.Context) *clientSpan {
	cs, _ := ctx.Value(clientSpanKey{}).(*clientSpan)
	return cs
}

// startClientSpan opens the client span of a vendor call under the request's
// live hop span and returns req rebound to it. With an edge's kept live span
// (jyx.176) the span is not made current, so the upstream's parent stays the
// gateway span. cs is nil (and req unchanged) when nothing is recording,
// including while agent-trace export runs without a live span.
func startClientSpan(req *http.Request, llm *models.LLM) (_ *http.Request, cs *clientSpan) {
	ctx := req.Context()
	st := hopFrom(ctx)
	if st == nil || !st.span.IsRecording() || llm == nil {
		return req, nil
	}
	model := requestModelName(req, llm)
	spanCtx, span := tracing.Tracer().Start(trace.ContextWithSpan(ctx, st.span),
		metrics.OperationChat+" "+model, trace.WithSpanKind(trace.SpanKindClient))
	cs = &clientSpan{span: span, hop: st, start: time.Now()}
	if span.IsRecording() {
		attrs := []attribute.KeyValue{
			attribute.String("gen_ai.operation.name", metrics.OperationChat),
			attribute.String("gen_ai.provider.name", metrics.GenAIProviderName(string(llm.Vendor))),
			attribute.String("gen_ai.request.model", model),
		}
		if host := req.URL.Hostname(); host != "" {
			attrs = append(attrs, attribute.String("server.address", host))
		}
		if port := upstreamPort(req); port > 0 {
			attrs = append(attrs, attribute.Int("server.port", port))
		}
		span.SetAttributes(attrs...)
	}
	if st.linked {
		spanCtx = ctx
	}
	return req.WithContext(context.WithValue(spanCtx, clientSpanKey{}, cs)), cs
}

func upstreamPort(req *http.Request) int {
	if p := req.URL.Port(); p != "" {
		n, _ := strconv.Atoi(p)
		return n
	}
	switch req.URL.Scheme {
	case "https":
		return 443
	case "http":
		return 80
	}
	return 0
}

// end ends the span once, whoever gets there first. errType "" is a
// success.
func (cs *clientSpan) end(errType string) {
	if cs == nil {
		return
	}
	cs.once.Do(func() {
		if errType != "" {
			cs.span.SetStatus(codes.Error, errType)
			cs.span.SetAttributes(attribute.String(attrErrorType, errType))
		}
		cs.span.End()
	})
}

// abandon ends a span whose request never reached the transport (a build or
// signing failure, a short-circuit) as failed. Once the transport has taken
// the span it ends it, so abandon does nothing.
func (cs *clientSpan) abandon() {
	if cs != nil && !cs.sent.Load() {
		cs.end(errTypeNotSent)
	}
}

// response records the upstream's status as its headers arrive.
func (cs *clientSpan) response(status int) {
	cs.hop.responded.Store(true)
	if !cs.span.IsRecording() {
		return
	}
	cs.span.SetAttributes(attribute.Int("http.response.status_code", status))
}

// firstByte records the time to the first response body byte.
func (cs *clientSpan) firstByte() {
	if cs.span.IsRecording() {
		cs.span.SetAttributes(attribute.Float64(attrUpstreamTTFB, time.Since(cs.start).Seconds()))
	}
}

// statusErrorType is error.type for an upstream status: the code itself for
// an error status (the HTTP client convention), "" otherwise.
func statusErrorType(status int) string {
	if status >= 400 {
		return strconv.Itoa(status)
	}
	return ""
}

// transportErrorType classifies a send or read failure for error.type.
func transportErrorType(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case isTimeoutErr(err):
		return "timeout"
	default:
		return "transport_error"
	}
}

// translatePhase is one attempt's request translation: its span, and the
// timing (TAS-135) its duration is added to.
type translatePhase struct {
	span   trace.Span
	timing *streamTiming
	start  time.Time
}

// startTranslate opens the aistudio.translate span of one attempt under the
// request's live hop span, and starts timing the translation; source is the
// API the client spoke (openai, anthropic) and target the LLM the attempt
// calls. End it with endTranslate.
func startTranslate(ctx context.Context, source string, target *models.LLM) translatePhase {
	_, span := startPhase(ctx, spanTranslate)
	if span.IsRecording() {
		span.SetAttributes(
			attribute.String(attrTranslateSource, source),
			attribute.String(attrTranslateTarget, metrics.GenAIProviderName(string(target.Vendor))),
		)
	}
	return translatePhase{span: span, timing: streamTimingFrom(ctx), start: time.Now()}
}

// endTranslate ends a translation, its span failed when the request could
// not be translated.
func endTranslate(tp translatePhase, failed bool) {
	tp.timing.timePhase(phaseTranslate, tp.start)
	if failed {
		endPhaseError(tp.span, errTypeInvalidRequest)
		return
	}
	tp.span.End()
}

// inAnalyzeSpan wraps a request's analysis job in an aistudio.analyze span
// under its live hop span. The span starts when the job does, on a context
// the request's end does not cancel, and ends however the job ends; it may
// outlive the hop span. With no live hop span fn is returned as is.
func inAnalyzeSpan(ctx context.Context, fn func()) func() {
	st := hopFrom(ctx)
	if st == nil || !st.span.IsRecording() {
		return fn
	}
	// The hop span has usually ended by the time the job runs, so it is
	// named as the parent here rather than checked again (startPhase).
	ctx = trace.ContextWithSpan(context.WithoutCancel(ctx), st.span)
	return func() {
		_, span := tracing.Tracer().Start(ctx, spanAnalyze, trace.WithSpanKind(trace.SpanKindInternal))
		st.mu.Lock()
		st.analyze = span
		st.mu.Unlock()
		defer func() {
			st.mu.Lock()
			if st.analyze == span {
				st.analyze = nil
			}
			st.mu.Unlock()
			span.End()
		}()
		fn()
	}
}

// noteAnalyzeUsage puts the response model and token usage the analysis
// parsed on the request's running aistudio.analyze span (the client span
// has ended by then, and the transport never parses a body). model is the
// model the response named, "" when it named none (a stream whose analysis
// reports no model, Bedrock): the chat record's name falls back to the
// requested model, which is not gen_ai.response.model. A hop no vendor
// answered (a blocked request) gets nothing. With two analysis jobs of one
// request running at once, the later one gets them.
func noteAnalyzeUsage(ctx context.Context, model string, rec *models.LLMChatRecord) {
	st := hopFrom(ctx)
	if st == nil || rec == nil || !st.responded.Load() {
		return
	}
	st.mu.Lock()
	span := st.analyze
	st.mu.Unlock()
	if span == nil || !span.IsRecording() {
		return
	}
	if model != "" {
		span.SetAttributes(attribute.String("gen_ai.response.model", model))
	}
	span.SetAttributes(
		attribute.Int("gen_ai.usage.input_tokens", rec.PromptTokens),
		attribute.Int("gen_ai.usage.output_tokens", rec.ResponseTokens),
	)
}

// markHopBlocked marks the request's live hop span blocked by a policy
// (reason is the rule). Its status is left to endProxySpan.
func markHopBlocked(ctx context.Context, reason string) {
	if st := hopFrom(ctx); st != nil {
		markBlocked(st.span, reason)
	}
}
