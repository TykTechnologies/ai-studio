package proxy

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident/agentspan"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref/vcsspan"
)

// startProxySpan gives one LLM proxy hop its span and returns the request
// rebound to the span's context, so everything downstream — including the
// upstream call — is a child of it.
//
// A request that came through requestStartMiddleware already has its hop span
// (opened before authentication): the handler adopts it, naming it for the
// operation and model. Any other caller (the chat interface, an embedded
// gateway, a test calling a handler directly) gets a hop span opened here,
// by the same rule (openHopSpan). Either way the caller ends it with
// endProxySpan.
//
// When tracing is disabled the global provider is OpenTelemetry's no-op, so this
// costs a couple of allocations and nothing leaves the process. The inbound
// traceparent is extracted regardless, which is what makes the gateway span join
// the caller's trace rather than starting an unrelated one.
func startProxySpan(r *http.Request, llm *models.LLM) (*http.Request, trace.Span) {
	// The GenAI conventions name a span "{operation} {model}".
	name := func() string { return metrics.OperationChat + " " + requestModelName(r, llm) }
	attrs := func() []attribute.KeyValue { return liveSpanAttributes(r, llm) }
	if st := hopFrom(r.Context()); st != nil && !st.adopted {
		st.adopted = true
		if st.span.IsRecording() {
			st.span.SetName(name())
			st.span.SetAttributes(attrs()...)
		}
		return r, st.span
	}
	r, span, st := openHopSpan(r, name(), attrs)
	if st != nil && span.IsRecording() { // the phases' parent
		st.adopted = true
		r = r.WithContext(context.WithValue(r.Context(), hopStateKey{}, st))
	}
	return r, span
}

// liveSpanAttributes are the live span's metadata attributes; it never
// carries content. An authenticated request also gets its identity
// (contract section 8), its place in its coding agent's session, the repository
// that agent works on and the allow
// decision: a handler runs only once authentication has let the request
// through.
func liveSpanAttributes(r *http.Request, llm *models.LLM) []attribute.KeyValue {
	out := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", metrics.OperationChat),
		attribute.String("gen_ai.provider.name", metrics.GenAIProviderName(string(llm.Vendor))),
		attribute.String("gen_ai.request.model", requestModelName(r, llm)),
	}
	if id := AuthIdentityFromContext(r.Context()); id != nil {
		out = append(out, identityspan.Attributes(id, id.AgentName)...)
		out = append(out, attribute.String(identityspan.AttrDecision, identityspan.DecisionAllow))
		out = append(out, agentspan.Attributes(agentident.CallFrom(r.Context()))...)
		if ref, ok := vcsref.From(r.Context()); ok {
			out = append(out, vcsspan.Attributes(ref)...)
		}
	}
	return out
}

// hopSpan is the request's live hop span: the one the request start
// middleware or startProxySpan opened, else the request's current span
// (with agent-trace export running and no live span kept, that is the
// gateway span, which records nothing here).
func hopSpan(ctx context.Context) trace.Span {
	if st := hopFrom(ctx); st != nil {
		return st.span
	}
	return trace.SpanFromContext(ctx)
}

// endProxySpan records the outcome and closes the span.
func endProxySpan(span trace.Span, statusCode int) {
	if statusCode >= 400 {
		span.SetStatus(codes.Error, http.StatusText(statusCode))
		span.SetAttributes(attribute.Int("http.response.status_code", statusCode))
	}
	span.End()
}

// requestModelName resolves the model this request targets. The validation
// middleware puts the parsed body model on the context; the LLM's own default is
// the fallback for routes that skip it.
func requestModelName(r *http.Request, llm *models.LLM) string {
	if v := r.Context().Value("model_name"); v != nil {
		if model, ok := v.(string); ok && model != "" {
			return model
		}
	}
	if llm.DefaultModel != "" {
		return llm.DefaultModel
	}
	return llm.Name
}
