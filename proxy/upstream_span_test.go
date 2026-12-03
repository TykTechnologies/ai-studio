package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// traceSpans returns the test trace's ended spans once want(spans) holds.
func traceSpans(t *testing.T, rec *tracetest.SpanRecorder, want func([]sdktrace.ReadOnlySpan) bool) []sdktrace.ReadOnlySpan {
	t.Helper()
	var out []sdktrace.ReadOnlySpan
	require.Eventually(t, func() bool {
		out = out[:0]
		for _, s := range rec.Ended() {
			if s.SpanContext().TraceID().String() == phaseTraceID {
				out = append(out, s)
			}
		}
		return want(out)
	}, 5*time.Second, 10*time.Millisecond)
	return out
}

func spansNamed(spans []sdktrace.ReadOnlySpan, name string, kind trace.SpanKind) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.Name() == name && s.SpanKind() == kind {
			out = append(out, s)
		}
	}
	return out
}

// has reports whether spans holds at least n spans of name and kind.
func has(n int, name string, kind trace.SpanKind) func([]sdktrace.ReadOnlySpan) bool {
	return func(spans []sdktrace.ReadOnlySpan) bool { return len(spansNamed(spans, name, kind)) >= n }
}

func noContentIn(t *testing.T, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	m := map[string]sdktrace.ReadOnlySpan{}
	for i, s := range spans {
		m[fmt.Sprintf("%s#%d", s.Name(), i)] = s
	}
	noContent(t, m)
}

// A buffered call: the vendor call is a CLIENT span under the hop span,
// named and described by the GenAI client convention, the upstream's parent,
// with its status and time to first byte; the analysis runs in an
// aistudio.analyze span under the hop span, which ends carrying the
// response model and token usage.
func TestUpstreamSpans_ClientAndAnalyzeUnderTheHopSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, nil)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	spans := traceSpans(t, rec, func(s []sdktrace.ReadOnlySpan) bool {
		return has(1, spanAnalyze, trace.SpanKindInternal)(s) && has(1, "chat gpt-4o", trace.SpanKindServer)(s)
	})
	hop := spansNamed(spans, "chat gpt-4o", trace.SpanKindServer)[0]
	clients := spansNamed(spans, "chat gpt-4o", trace.SpanKindClient)
	require.Len(t, clients, 1)
	client := clients[0]
	childOf(t, client, hop)
	assert.Equal(t, codes.Unset, client.Status().Code)
	assert.Equal(t, "chat", phaseAttr(client, "gen_ai.operation.name"))
	assert.Equal(t, "openai", phaseAttr(client, "gen_ai.provider.name"))
	assert.Equal(t, "gpt-4o", phaseAttr(client, "gen_ai.request.model"))
	assert.Equal(t, "127.0.0.1", phaseAttr(client, "server.address"))
	assert.NotEmpty(t, phaseAttr(client, "server.port"))
	assert.Equal(t, "200", phaseAttr(client, "http.response.status_code"))
	assert.NotEmpty(t, phaseAttr(client, attrUpstreamTTFB))
	assert.False(t, client.EndTime().After(hop.EndTime()), "the client span ends within the hop")

	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0].Headers.Get("traceparent"), client.SpanContext().SpanID().String(), "the vendor's parent is the client span")

	analyze := spansNamed(spans, spanAnalyze, trace.SpanKindInternal)
	require.Len(t, analyze, 1)
	childOf(t, analyze[0], hop)
	// The response's model and usage, parsed in analysis, are on its span.
	assert.Equal(t, "gpt-4o", phaseAttr(analyze[0], "gen_ai.response.model"))
	assert.Equal(t, "6", phaseAttr(analyze[0], "gen_ai.usage.input_tokens"))
	assert.Equal(t, "5", phaseAttr(analyze[0], "gen_ai.usage.output_tokens"))
	assert.Empty(t, phaseAttr(client, "gen_ai.usage.input_tokens"), "the transport parses no body")
	assert.Empty(t, spansNamed(spans, spanTranslate, trace.SpanKindInternal), "nothing is translated on a pass-through")
	noContentIn(t, spans)
}

// A streamed call's client span covers the whole upstream read: its time to
// first byte is the first chunk's, and it ends after the last chunk.
func TestUpstreamSpans_StreamClientSpanCoversTheRead(t *testing.T) {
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

	spans := traceSpans(t, rec, func(s []sdktrace.ReadOnlySpan) bool {
		return has(1, "chat gpt-4o", trace.SpanKindServer)(s) && has(1, spanAnalyze, trace.SpanKindInternal)(s)
	})
	hop := spansNamed(spans, "chat gpt-4o", trace.SpanKindServer)[0]
	client := spansNamed(spans, "chat gpt-4o", trace.SpanKindClient)[0]
	childOf(t, client, hop)
	assert.GreaterOrEqual(t, client.EndTime().Sub(client.StartTime()), pause, "the client span ended before the last chunk")
	var ttfb float64
	_, err := fmt.Sscan(phaseAttr(client, attrUpstreamTTFB), &ttfb)
	require.NoError(t, err)
	assert.Less(t, ttfb, pause.Seconds(), "time to first byte is the first chunk's")
	assert.Equal(t, codes.Unset, client.Status().Code)
}

// /ai/ failover: the outer hop translates the request once per attempt, and
// each attempt's inner hop makes one client span; the failed attempt's is
// an error with the vendor's status as error.type.
func TestUpstreamSpans_OneClientSpanPerFailoverAttempt(t *testing.T) {
	rec := withSpanRecorder(t)
	h := newFailoverHarness(t, serveStatus(http.StatusInternalServerError), serveOpenAIText("hello"), nil)

	resp, body := h.post("/ai/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	spans := traceSpans(t, rec, func(s []sdktrace.ReadOnlySpan) bool {
		return has(3, "chat gpt-4o", trace.SpanKindServer)(s) && has(2, "chat gpt-4o", trace.SpanKindClient)(s)
	})
	var outer sdktrace.ReadOnlySpan
	for _, s := range spansNamed(spans, "chat gpt-4o", trace.SpanKindServer) {
		if s.Parent().SpanID().String() == phaseCallerID {
			outer = s
		}
	}
	require.NotNil(t, outer)
	translates := spansNamed(spans, spanTranslate, trace.SpanKindInternal)
	require.Len(t, translates, 2, "one translation per attempt")
	for _, tr := range translates {
		childOf(t, tr, outer)
		assert.Equal(t, "openai", phaseAttr(tr, attrTranslateSource))
		assert.Equal(t, "openai", phaseAttr(tr, attrTranslateTarget))
		assert.Equal(t, codes.Unset, tr.Status().Code)
	}

	byStatus := map[string]sdktrace.ReadOnlySpan{}
	for _, c := range spansNamed(spans, "chat gpt-4o", trace.SpanKindClient) {
		assert.NotEqual(t, outer.SpanContext().SpanID(), c.Parent().SpanID(), "the outer hop calls the loopback, not a vendor")
		byStatus[phaseAttr(c, "http.response.status_code")] = c
	}
	require.Contains(t, byStatus, "500")
	require.Contains(t, byStatus, "200")
	assert.Equal(t, codes.Error, byStatus["500"].Status().Code)
	assert.Equal(t, "500", phaseAttr(byStatus["500"], attrErrorType))
	assert.Equal(t, codes.Unset, byStatus["200"].Status().Code)
	noContentIn(t, spans)
}

// A request that never reaches the transport (here SigV4 signing fails)
// ends its client span as not sent; once the transport took a span,
// abandoning it changes nothing.
func TestUpstreamSpans_NotSentEndsTheClientSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	llm := &models.LLM{Name: "Bedrock", Vendor: models.BEDROCK, DefaultModel: "claude"}
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }))
	t.Cleanup(vendor.Close)
	in := httptest.NewRequest(http.MethodPost, "/llm/rest/bedrock/model/claude/converse", nil)
	in.Header.Set("traceparent", phaseInbound)
	in, hop := startProxySpan(in, llm)

	send := func(sign func(*http.Request) error) (*clientSpan, error) {
		out, err := http.NewRequestWithContext(in.Context(), http.MethodPost, vendor.URL, nil)
		require.NoError(t, err)
		out, cs := startClientSpan(out, llm)
		require.NotNil(t, cs)
		defer cs.abandon()
		resp, err := (&sigV4Transport{base: &timedTransport{base: http.DefaultTransport}, sign: sign}).RoundTrip(out)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		return cs, err
	}
	_, err := send(func(*http.Request) error { return errors.New("no credentials") })
	require.Error(t, err)
	_, err = send(func(*http.Request) error { return nil })
	require.NoError(t, err)
	endProxySpan(hop, http.StatusOK)

	spans := traceSpans(t, rec, has(2, "chat claude", trace.SpanKindClient))
	clients := spansNamed(spans, "chat claude", trace.SpanKindClient)
	require.Len(t, clients, 2)
	failed, sent := clients[0], clients[1]
	assert.Equal(t, codes.Error, failed.Status().Code)
	assert.Equal(t, errTypeNotSent, phaseAttr(failed, attrErrorType))
	assert.Equal(t, codes.Unset, sent.Status().Code)
	assert.Equal(t, "200", phaseAttr(sent, "http.response.status_code"))
}

// A transport failure ends the client span at once, failed.
func TestUpstreamSpans_TransportErrorFailsTheClientSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	in := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	in.Header.Set("traceparent", phaseInbound)
	in, hop := startProxySpan(in, llm)
	ctx, cancel := context.WithCancel(in.Context())
	cancel()
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:1/", nil)
	require.NoError(t, err)
	out, cs := startClientSpan(out, llm)
	_, err = (&timedTransport{base: http.DefaultTransport}).RoundTrip(out)
	require.Error(t, err)
	cs.abandon()
	endProxySpan(hop, http.StatusBadGateway)

	client := spansNamed(traceSpans(t, rec, has(1, "chat gpt-4o", trace.SpanKindClient)), "chat gpt-4o", trace.SpanKindClient)[0]
	assert.Equal(t, codes.Error, client.Status().Code)
	assert.Equal(t, "canceled", phaseAttr(client, attrErrorType))
}

// The analyze span ends however the analysis ends, a panic included, and
// after the request's context is cancelled.
func TestUpstreamSpans_AnalyzeSpanAlwaysEnds(t *testing.T) {
	rec := withSpanRecorder(t)
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	in := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	in.Header.Set("traceparent", phaseInbound)
	in, hop := startProxySpan(in, llm)
	ctx, cancel := context.WithCancel(in.Context())
	job := inAnalyzeSpan(ctx, func() { panic("analysis failed") })
	cancel()
	endProxySpan(hop, http.StatusOK)
	func() {
		defer func() { _ = recover() }()
		job()
	}()

	spans := traceSpans(t, rec, has(1, spanAnalyze, trace.SpanKindInternal))
	analyze := spansNamed(spans, spanAnalyze, trace.SpanKindInternal)[0]
	assert.Equal(t, hop.SpanContext().SpanID(), analyze.Parent().SpanID())
	assert.True(t, analyze.StartTime().After(hop.(sdktrace.ReadOnlySpan).EndTime()), "it may outlive the hop span")
}

// Budget and rate-limit blocks happen outside any phase: the hop span says
// so, while its status stays Error for the 4xx.
func TestUpstreamSpans_HopSpanMarksBudgetBlock(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, nil)
	h.proxy.budgetService = denyBudget{err: fmt.Errorf("budget exceeded: app monthly budget is 0")}

	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	hop := spansNamed(traceSpans(t, rec, has(1, "chat gpt-4o", trace.SpanKindServer)), "chat gpt-4o", trace.SpanKindServer)[0]
	assert.Equal(t, outcomeBlocked, phaseAttr(hop, attrOutcome))
	assert.Equal(t, "budget", phaseAttr(hop, attrBlockReason))
	assert.Equal(t, codes.Error, hop.Status().Code)
	assert.Empty(t, h.primaryVendor.calls())

	// No vendor answered, so the analysis of the refusal reports no response
	// model and no usage (midsommar-clean-d2hm.51).
	h.proxy.waitForAnalyzers()
	analyze := spansNamed(traceSpans(t, rec, has(1, spanAnalyze, trace.SpanKindInternal)), spanAnalyze, trace.SpanKindInternal)
	for _, a := range analyze {
		for _, key := range []string{"gen_ai.response.model", "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens"} {
			assert.Empty(t, phaseAttr(a, key), key)
		}
	}
}

// A stream's analysis reports the model the response named, never the
// requested model it falls back to for the chat record
// (midsommar-clean-d2hm.51), with the stream's usage.
func TestUpstreamSpans_StreamResponseModelIsNotTheRequestedModel(t *testing.T) {
	rec := withSpanRecorder(t)
	h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mock","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mock","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":5,"total_tokens":11}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })

	resp, body := h.post("/llm/stream/primary/v1/chat/completions",
		`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "traceparent", phaseInbound)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

	var analyze sdktrace.ReadOnlySpan
	traceSpans(t, rec, func(spans []sdktrace.ReadOnlySpan) bool {
		for _, s := range spansNamed(spans, spanAnalyze, trace.SpanKindInternal) {
			if phaseAttr(s, "gen_ai.usage.output_tokens") != "" {
				analyze = s
			}
		}
		return analyze != nil
	})
	if model := phaseAttr(analyze, "gen_ai.response.model"); model != "" {
		assert.Equal(t, "gpt-4o-mock", model, "only a model the response named")
	}
	assert.Equal(t, "6", phaseAttr(analyze, "gen_ai.usage.input_tokens"))
	assert.Equal(t, "5", phaseAttr(analyze, "gen_ai.usage.output_tokens"))
}

func TestUpstreamSpans_HopSpanMarksRateLimitBlock(t *testing.T) {
	rec := withSpanRecorder(t)
	h := newNativeHarness(t, nativeHarnessOpts{config: &Config{NativeMaxInProgressPerApp: 1}})
	resp, out := h.do(h.keyA, http.MethodPost, batchesPath, batchCreateBody("claude-luna"))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	resp, out = h.do(h.keyA, http.MethodPost, batchesPath, batchCreateBody("claude-luna"), "traceparent", phaseInbound)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, string(out))

	var hop sdktrace.ReadOnlySpan
	traceSpans(t, rec, func(spans []sdktrace.ReadOnlySpan) bool {
		for _, s := range spans {
			if s.SpanKind() == trace.SpanKindServer {
				hop = s
			}
		}
		return hop != nil
	})
	assert.Equal(t, outcomeBlocked, phaseAttr(hop, attrOutcome))
	assert.Equal(t, "rate_limit", phaseAttr(hop, attrBlockReason))
	assert.Equal(t, codes.Error, hop.Status().Code)
}

// A post-auth plugin hook that blocks (where plugin rate limiters run)
// marks its span, the auth span and the hop span blocked, not failed.
func TestUpstreamSpans_PostAuthHookBlocks(t *testing.T) {
	rec := withSpanRecorder(t)
	h := phaseHarness(t, &AuthHooks{PostAuth: func(w http.ResponseWriter, _ *http.Request, _ uint) bool {
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}})

	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", phaseBody, "traceparent", phaseInbound)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	spans := phaseSpans(t, rec, spanRequest)
	for _, name := range []string{spanAuth, spanPostAuth, spanRequest} {
		s := spans[name]
		require.NotNil(t, s, "spans: %v", spanNames(spans))
		assert.Equal(t, outcomeBlocked, phaseAttr(s, attrOutcome), name)
		assert.Equal(t, "post_auth", phaseAttr(s, attrBlockReason), name)
	}
	assert.Equal(t, codes.Unset, spans[spanPostAuth].Status().Code)
	assert.Equal(t, codes.Unset, spans[spanAuth].Status().Code)
	childOf(t, spans[spanPostAuth], spans[spanAuth])
	assert.Empty(t, h.primaryVendor.calls())
}

// With nothing recording, the part 2 helpers build nothing.
func TestUpstreamSpans_OffPathAllocatesNothing(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	llm := &models.LLM{Vendor: models.OPENAI}
	fn := func() {}
	allocs := testing.AllocsPerRun(100, func() {
		out, cs := startClientSpan(r, llm)
		cs.abandon()
		_ = out
		endTranslate(startTranslate(r.Context(), translateFromOpenAI, llm), false)
		_ = inAnalyzeSpan(r.Context(), fn)
		markHopBlocked(r.Context(), "budget")
	})
	assert.Zero(t, allocs)
}

// A request the /llm/ hop's rate limiter refuses (TAS-50, 429) ends the hop
// span the handler adopted, marked blocked by rate_limit, with status Error
// for the 429 (the hop status rule), and never opens a client span: the
// limiter runs before any vendor call site. Buffered and streamed.
func TestUpstreamSpans_RateLimitRefusalEndsTheHopSpan(t *testing.T) {
	rec := withSpanRecorder(t)
	for _, ep := range []struct{ path, body string }{
		{"/llm/rest/primary/v1/chat/completions", phaseBody},
		{"/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(ep.path, func(t *testing.T) {
			rec.Reset()
			h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 1))
			h.proxy.SetRateLimiter(rl)
			resp, body := h.post(ep.path, ep.body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

			resp, _ = h.post(ep.path, ep.body, "traceparent", phaseInbound)
			require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

			spans := traceSpans(t, rec, has(1, "chat gpt-4o", trace.SpanKindServer))
			hop := spansNamed(spans, "chat gpt-4o", trace.SpanKindServer)[0]
			assert.Equal(t, phaseCallerID, hop.Parent().SpanID().String())
			assert.Equal(t, codes.Error, hop.Status().Code)
			assert.Equal(t, "429", phaseAttr(hop, "http.response.status_code"))
			assert.Equal(t, outcomeBlocked, phaseAttr(hop, attrOutcome))
			assert.Equal(t, "rate_limit", phaseAttr(hop, attrBlockReason))
			assert.Empty(t, spansNamed(spans, "chat gpt-4o", trace.SpanKindClient), "no vendor call, no client span")
			assert.NotEmpty(t, spansNamed(spans, spanAuth, trace.SpanKindInternal))
			assert.Len(t, h.primaryVendor.calls(), 1, "only the first request reached the vendor")
		})
	}
}

// A client that leaves an /ai/ call (TAS-50 #1226: the loopback hop runs on
// the request's context) leaves no span open: the translate span has ended
// before the vendor call, and the inner hop's client span ends with the
// cancellation as an error. Buffered and streamed.
func TestUpstreamSpans_ClientLeavingTheBridgeEndsEverySpan(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run("stream="+strconv.FormatBool(stream), func(t *testing.T) {
			rec := withSpanRecorder(t)
			arrived := make(chan struct{}, 1)
			release := make(chan struct{})
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\n", openAIChunk("partial", nil))
					w.(http.Flusher).Flush()
				}
				arrived <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
			t.Cleanup(func() { close(release) })

			body := phaseBody
			if stream {
				body = `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost,
				"http://127.0.0.1:"+strconv.Itoa(h.port)+"/ai/primary/v1/chat/completions", strings.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("traceparent", phaseInbound)
			done := make(chan struct{})
			go func() {
				defer close(done)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return // the buffered call is cancelled before any response
				}
				defer resp.Body.Close()
				_, _ = bufio.NewReader(resp.Body).ReadString('\n')
				cancel()
			}()
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("the vendor never received the request")
			}
			if !stream {
				cancel()
			}
			<-done

			spans := traceSpans(t, rec, func(s []sdktrace.ReadOnlySpan) bool {
				return has(1, "chat gpt-4o", trace.SpanKindClient)(s) && has(2, "chat gpt-4o", trace.SpanKindServer)(s)
			})
			client := spansNamed(spans, "chat gpt-4o", trace.SpanKindClient)[0]
			assert.Equal(t, codes.Error, client.Status().Code)
			assert.Equal(t, "canceled", phaseAttr(client, attrErrorType))
			require.Len(t, spansNamed(spans, spanTranslate, trace.SpanKindInternal), 1)
			require.Eventually(t, func() bool {
				for _, s := range rec.Started() {
					if s.SpanContext().TraceID().String() == phaseTraceID && s.EndTime().IsZero() {
						return false
					}
				}
				return true
			}, 5*time.Second, 10*time.Millisecond, "a span of the trace was never ended")
		})
	}
}
