package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const (
	phaseTraceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
	phaseCallerID = "00f067aa0ba902b7"
	phaseInbound  = "00-" + phaseTraceID + "-" + phaseCallerID + "-01"
	// phaseSecret is message content: no span may carry it.
	phaseSecret = "phase-span-secret-prompt"
	phaseBody   = `{"model":"gpt-4o","messages":[{"role":"user","content":"` + phaseSecret + `"}]}`
)

// phaseSpans waits until a span named last has ended in the test trace, then
// returns the trace's ended spans by name (one span per name expected). A
// CLIENT span is keyed clientKey(name), since the upstream call is named
// like the hop span.
func phaseSpans(t *testing.T, rec *tracetest.SpanRecorder, last string) map[string]sdktrace.ReadOnlySpan {
	t.Helper()
	byName := map[string]sdktrace.ReadOnlySpan{}
	require.Eventually(t, func() bool {
		byName = map[string]sdktrace.ReadOnlySpan{}
		for _, s := range rec.Ended() {
			if s.SpanContext().TraceID().String() == phaseTraceID {
				key := s.Name()
				if s.SpanKind() == trace.SpanKindClient {
					key = clientKey(key)
				}
				byName[key] = s
			}
		}
		_, ok := byName[last]
		return ok
	}, 5*time.Second, 10*time.Millisecond, "span %q never ended", last)
	return byName
}

func clientKey(name string) string { return "client " + name }

func spanNames(spans map[string]sdktrace.ReadOnlySpan) []string {
	var out []string
	for n := range spans {
		out = append(out, n)
	}
	return out
}

func childOf(t *testing.T, child, parent sdktrace.ReadOnlySpan) {
	t.Helper()
	assert.Equal(t, parent.SpanContext().SpanID(), child.Parent().SpanID(), "%s must be a child of %s", child.Name(), parent.Name())
	assert.False(t, child.EndTime().Before(child.StartTime()), "%s has no duration", child.Name())
}

func phaseAttr(s sdktrace.ReadOnlySpan, key string) string {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return a.Value.Emit()
		}
	}
	return ""
}

// noContent fails if any span attribute or status carries the prompt.
func noContent(t *testing.T, spans map[string]sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, s := range spans {
		assert.NotContains(t, s.Status().Description, phaseSecret, s.Name())
		for _, a := range s.Attributes() {
			assert.NotContains(t, a.Value.Emit(), phaseSecret, "%s %s", s.Name(), a.Key)
		}
	}
}

// phaseHarness is a live proxy with no-op pre- and post-auth plugin hooks
// and a script filter on the LLM that blocks a request saying "forbidden".
func phaseHarness(t *testing.T, hooks *AuthHooks) *failoverHarness {
	h := newFailoverHarness(t, serveOpenAIText("hello"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{{Name: "no-forbidden", Script: []byte(`
text := import("text")
hit := false
for m in input.messages {
    if text.contains(m.content, "forbidden") { hit = true }
}
output := {block: hit, message: "forbidden content"}
`)}}
	})
	if hooks == nil {
		hooks = &AuthHooks{
			PreAuth:  func(http.ResponseWriter, *http.Request) bool { return false },
			PostAuth: func(http.ResponseWriter, *http.Request, uint) bool { return false },
		}
	}
	h.proxy.SetAuthHooks(hooks)
	return h
}

// A request through the gateway is one trace, joined to the caller's: the
// hop span (opened before authentication and named for the call once the
// handler adopts it) has the auth span (with the plugin hooks under it) and
// the filters span as children, and the vendor call is a child of the hop
// span, not of auth. No span carries the prompt.
func TestPhaseSpans_OneTraceUnderTheHopSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, nil)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	spans := phaseSpans(t, rec, "chat gpt-4o")
	hop := spans["chat gpt-4o"]
	require.NotNil(t, hop)
	assert.Equal(t, trace.SpanKindServer, hop.SpanKind())
	assert.Equal(t, phaseCallerID, hop.Parent().SpanID().String(), "the hop span joins the caller's trace")
	assert.NotContains(t, spanNames(spans), spanRequest, "the handler adopted the hop span")
	for _, name := range []string{spanAuth, spanPreAuth, spanPostAuth, spanFilters} {
		require.Contains(t, spans, name, "spans: %v", spanNames(spans))
		assert.Equal(t, codes.Unset, spans[name].Status().Code, name)
		assert.Empty(t, phaseAttr(spans[name], attrOutcome), name)
	}
	childOf(t, spans[spanAuth], hop)
	childOf(t, spans[spanPreAuth], spans[spanAuth])
	childOf(t, spans[spanPostAuth], spans[spanAuth])
	childOf(t, spans[spanFilters], hop)
	assert.Equal(t, "1", phaseAttr(spans[spanFilters], attrFilterCount))

	client := spans[clientKey("chat gpt-4o")]
	require.NotNil(t, client, "spans: %v", spanNames(spans))
	childOf(t, client, hop)
	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0].Headers.Get("traceparent"), client.SpanContext().SpanID().String(), "the vendor call is a child of the hop span, through the client span")
	noContent(t, spans)
}

// A streamed call's hop span still covers the whole stream: the phase spans
// end before the vendor answers, the hop span after its last chunk.
func TestPhaseSpans_StreamCoveredByTheHopSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	const pause = 150 * time.Millisecond
	h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", openAIChunk("hel", nil))
		w.(http.Flusher).Flush()
		time.Sleep(pause)
		stop := "stop"
		fmt.Fprintf(w, "data: %s\n\n", openAIChunk("lo", &stop))
		fmt.Fprint(w, "data: [DONE]\n\n")
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })

	resp, body := h.post("/llm/stream/primary/v1/chat/completions",
		`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	spans := phaseSpans(t, rec, "chat gpt-4o")
	hop, auth := spans["chat gpt-4o"], spans[spanAuth]
	require.NotNil(t, auth, "spans: %v", spanNames(spans))
	assert.GreaterOrEqual(t, hop.EndTime().Sub(hop.StartTime()), pause, "the hop span ended before the stream did")
	assert.Less(t, auth.EndTime().Sub(auth.StartTime()), pause)
	childOf(t, auth, hop)
}

// A request that fails authentication still has its hop span, under the
// neutral name since no handler ran, with the auth span failed.
func TestPhaseSpans_FailedAuth(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, nil)

	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound, "Authorization", "Bearer not-a-key")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	spans := phaseSpans(t, rec, spanRequest)
	hop := spans[spanRequest]
	assert.Equal(t, codes.Error, hop.Status().Code)
	assert.Equal(t, phaseCallerID, hop.Parent().SpanID().String())
	auth := spans[spanAuth]
	require.NotNil(t, auth, "spans: %v", spanNames(spans))
	childOf(t, auth, hop)
	assert.Equal(t, codes.Error, auth.Status().Code)
	assert.Equal(t, "unauthenticated", phaseAttr(auth, attrErrorType))
	assert.NotContains(t, spans, spanFilters)
	for name := range spans {
		assert.False(t, strings.HasPrefix(name, "chat"), "no handler ran, so no span is named for an operation: %s", name)
	}
	noContent(t, spans)
}

// A pre-auth plugin hook that blocks marks its span and the auth span
// blocked, not failed.
func TestPhaseSpans_PreAuthHookBlocks(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, &AuthHooks{PreAuth: func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusForbidden)
		return true
	}})

	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	spans := phaseSpans(t, rec, spanRequest)
	for _, name := range []string{spanAuth, spanPreAuth} {
		s := spans[name]
		require.NotNil(t, s, "spans: %v", spanNames(spans))
		assert.Equal(t, codes.Unset, s.Status().Code, name)
		assert.Equal(t, outcomeBlocked, phaseAttr(s, attrOutcome), name)
		assert.Equal(t, "pre_auth", phaseAttr(s, attrBlockReason), name)
	}
	childOf(t, spans[spanPreAuth], spans[spanAuth])
}

// An edge that keeps its live span while agent-trace export runs (jyx.176):
// the phases are children of the live span, which links the gateway span,
// and the vendor's parent stays the gateway span the assembled trace uses.
func TestPhaseSpans_KeptLiveSpanCarriesThePhases(t *testing.T) {
	rec := withSpanRecorder(t)
	withCapture(t)
	agenttrace.SetExportActive(true)
	agenttrace.SetKeepLiveSpan(true)
	t.Cleanup(func() { agenttrace.SetExportActive(false); agenttrace.SetKeepLiveSpan(false) })
	h := phaseHarness(t, nil)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	spans := phaseSpans(t, rec, "chat gpt-4o")
	live := spans["chat gpt-4o"]
	require.Len(t, live.Links(), 1)
	gateway := live.Links()[0].SpanContext.SpanID()
	require.NotEqual(t, gateway, live.SpanContext().SpanID())
	childOf(t, spans[spanAuth], live)
	childOf(t, spans[spanFilters], live)
	childOf(t, spans[spanPostAuth], spans[spanAuth])
	client := spans[clientKey("chat gpt-4o")]
	require.NotNil(t, client, "spans: %v", spanNames(spans))
	childOf(t, client, live)

	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0].Headers.Get("traceparent"), gateway.String(), "the vendor's parent is the gateway span, not the client span")
	noContent(t, spans)
}

// With agent-trace export running and no live span kept (jyx.32), the
// assembled trace describes the call: the gateway emits no hop span and no
// phase span, so nothing is described twice.
func TestPhaseSpans_NoneWhileAgentTraceExportRuns(t *testing.T) {
	rec := withSpanRecorder(t)
	withCapture(t)
	agenttrace.SetExportActive(true)
	t.Cleanup(func() { agenttrace.SetExportActive(false) })
	h := phaseHarness(t, nil)

	for _, b := range []string{phaseBody, `{"model":"gpt-4o","messages":[{"role":"user","content":"forbidden"}]}`} {
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", b, "traceparent", phaseInbound)
		require.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, resp.StatusCode, "%s", body)
	}
	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound, "Authorization", "Bearer not-a-key")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	for _, s := range rec.Ended() {
		if s.SpanContext().TraceID().String() == phaseTraceID {
			t.Errorf("unexpected live span %q", s.Name())
		}
	}
}

// fakeFilter is a request filter runner with a fixed result.
type fakeFilter struct {
	out *scripting.ScriptOutput
	err error
}

func (f fakeFilter) RunScript(*scripting.ScriptInput, services.ServiceInterface) (*scripting.ScriptOutput, error) {
	return f.out, f.err
}

// A caller that does not come through the request start middleware (a
// handler called directly, as the chat interface or a host may) still gets a
// hop span from startProxySpan, and the filters run under it; a filter
// error fails the filters span.
func TestPhaseSpans_HopSpanWithoutTheMiddleware(t *testing.T) {
	rec := withSpanRecorder(t)
	p := New(nil, nil, &Config{})
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", strings.NewReader(phaseBody))
	r.Header.Set("traceparent", phaseInbound)

	r, span := startProxySpan(r, llm)
	_, err := p.runRequestFiltersWith([]requestFilterRunner{
		{filter: &models.Filter{Name: "broken"}, runner: fakeFilter{err: errors.New("boom " + phaseSecret)}},
	}, llm, r, []byte(phaseBody), "openai", "gpt-4o", nil)
	require.Error(t, err)
	endProxySpan(span, http.StatusInternalServerError)

	spans := phaseSpans(t, rec, "chat gpt-4o")
	hop := spans["chat gpt-4o"]
	assert.Equal(t, phaseCallerID, hop.Parent().SpanID().String())
	f := spans[spanFilters]
	require.NotNil(t, f, "spans: %v", spanNames(spans))
	childOf(t, f, hop)
	assert.Equal(t, codes.Error, f.Status().Code)
	assert.Equal(t, "filter_error", phaseAttr(f, attrErrorType))
	noContent(t, spans)
}

// With nothing recording, the phase helpers are no-ops that build nothing.
func TestPhaseSpans_OffPathAllocatesNothing(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	allocs := testing.AllocsPerRun(100, func() {
		_, span := startPhase(r.Context(), spanFilters)
		endFiltersPhase(span, 1, nil)
		markBlocked(span, "x")
	})
	assert.Zero(t, allocs)
}
