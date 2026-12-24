package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

// TAS-135 LP3: the landmarks and gateway phases are recorded on the chat
// record, and the attempt markers on the proxy log.

// recordedExchange waits for the request's analytics and returns its one
// chat record and its proxy logs.
func (h *failoverHarness) recordedExchange() (models.LLMChatRecord, []models.ProxyLog) {
	h.t.Helper()
	waitForAnalytics(h.t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(h.t, recs, 1)
	return recs[0], h.proxyLogs()
}

func msOf(t *testing.T, v *int64, what string) time.Duration {
	t.Helper()
	require.NotNil(t, v, "%s not recorded", what)
	return time.Duration(*v) * time.Millisecond
}

// phaseSum is the record's phases, which with the other gateway work make up
// its end-to-end latency.
func phaseSum(t *testing.T, rec models.LLMChatRecord) time.Duration {
	t.Helper()
	sum := msOf(t, rec.ProviderMS, "provider") + msOf(t, rec.OverheadAuthMS, "auth") +
		msOf(t, rec.OverheadFiltersMS, "filters") + msOf(t, rec.OverheadResponseMS, "response")
	if rec.OverheadTranslateMS != nil {
		sum += msOf(t, rec.OverheadTranslateMS, "translate")
	}
	return sum
}

// assertPhasesAddUp: the phases sum to the end-to-end latency, never more, so
// none is counted twice, and to at least known: what the test made them take
// (the vendor's time, slow filters). The rest of the latency is the gateway
// work outside the timed phases (routing, relaying, the loopback hop), as long
// as the machine's load makes it.
func assertPhasesAddUp(t *testing.T, rec models.LLMChatRecord, known time.Duration) {
	t.Helper()
	total := time.Duration(rec.TotalTimeMS) * time.Millisecond
	require.GreaterOrEqual(t, known, 100*time.Millisecond, "too short a request to check its phases")
	sum := phaseSum(t, rec)
	assert.LessOrEqual(t, sum, total+2*time.Millisecond, "phases %v exceed the total %v", sum, total)
	assert.GreaterOrEqual(t, sum, known-4*time.Millisecond, "phases %v, each cut to whole ms; total %v", sum, total)
}

// heldWithin checks a response filter time the record took off a provider time
// (one of the landmarks' Held times): it has no part of the evaluations that
// came later. Without a slow evaluation it is short, but as long as the load
// makes it, and the vendor's own time may lie in it.
func (h *failoverHarness) heldWithin(rec models.LLMChatRecord, held, later time.Duration) time.Duration {
	h.t.Helper()
	assert.LessOrEqual(h.t, held.Truncate(time.Millisecond)+later, msOf(h.t, rec.OverheadResponseMS, "response filters"), "evaluations taken off a provider time")
	return held
}

// slowGuardrail is a guardrail that holds each evaluation for delay and
// passes, on the request (response false) or the response side.
func slowGuardrail(delay time.Duration, response bool) *models.Filter {
	name := "test_slow_" + delay.String()
	slowGuardrailsMu.Lock()
	if !slowGuardrails[name] {
		slowGuardrails[name] = true
		guardrails.RegisterSpec(guardrails.Spec{Name: name, DisplayName: name, OpenDetectors: true})
		guardrails.RegisterFactory(name, func(guardrails.Config) (guardrails.Provider, error) {
			return slowStreamFlagger{delay: delay}, nil
		})
	}
	slowGuardrailsMu.Unlock()
	f := &models.Filter{Name: name, Kind: models.FilterKindGuardrail, ResponseFilter: response, Config: models.JSONMap{
		"provider": name, "detectors": []any{map[string]any{"name": "x"}}, "on_detect": "block", "timeout_ms": noTimeoutMs,
	}}
	if response {
		f.Config["stream"] = map[string]any{"evaluate_every_chars": 1}
	}
	return f
}

var (
	slowGuardrailsMu sync.Mutex
	slowGuardrails   = map[string]bool{}
)

// A stream through a mock vendor (message_start at once, text at 800 ms)
// records every streaming column, and its phases add up.
func TestPerformanceRecord_Stream(t *testing.T) {
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(slowAnthropic(800*time.Millisecond)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, logs := h.recordedExchange()

	require.NotNil(t, rec.Streaming)
	assert.True(t, *rec.Streaming)
	assertBetween(t, clock.vendorTook(t, 2), msOf(t, rec.TTFTMS, "ttft"), clock.whole(), "ttft")
	assertBetween(t, clock.vendorTook(t, 2), msOf(t, rec.FirstAnswerMS, "first answer"), clock.whole(), "first answer")
	assertBetween(t, clock.vendorTook(t, 2), msOf(t, rec.ProviderTTFTMS, "provider ttft"), clock.whole(), "provider ttft")
	assertBetween(t, clock.vendorTook(t, -1), msOf(t, rec.ProviderMS, "provider"), clock.whole(), "provider")
	assert.Zero(t, msOf(t, rec.GenerationMS, "generation"), "one text event")
	assert.Zero(t, msOf(t, rec.OverheadResponseMS, "response hold"), "no response filters")
	assert.Equal(t, int64(0), *rec.OverheadFiltersMS, "no request filters")
	assert.Nil(t, rec.OverheadTranslateMS, "nothing translated")
	msOf(t, rec.OverheadAuthMS, "auth")
	assertPhasesAddUp(t, rec, clock.vendorTook(t, -1))

	require.Len(t, logs, 1)
	require.NotNil(t, logs[0].RequestedModel)
	assert.Equal(t, "claude-x", *logs[0].RequestedModel)
	require.NotNil(t, logs[0].GatewayRefused)
	assert.False(t, *logs[0].GatewayRefused)
	assert.Nil(t, logs[0].RouterID, "no router")
}

// A request filter that takes 300 ms counts in request filters; a response
// guardrail that holds each evaluation 500 ms counts in the response hold,
// which is how much later the caller got the first token.
func TestPerformanceRecord_FilterPhases(t *testing.T) {
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(slowAnthropic(100*time.Millisecond)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{slowGuardrail(300*time.Millisecond, false), slowGuardrail(500*time.Millisecond, true)}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, _ := h.recordedExchange()

	const requestFilter, evaluation = 300 * time.Millisecond, 500 * time.Millisecond
	assertBetween(t, requestFilter, msOf(t, rec.OverheadFiltersMS, "filters"), clock.beforeVendor(), "request filters")
	ttft, provider := msOf(t, rec.TTFTMS, "ttft"), msOf(t, rec.ProviderTTFTMS, "provider ttft")
	// The caller's TTFT holds the request filters and the first-token hold
	// (at least one 500 ms evaluation); the provider's neither.
	total := time.Duration(rec.TotalTimeMS) * time.Millisecond
	assert.GreaterOrEqual(t, ttft, requestFilter+provider+evaluation, "first-token hold")
	assert.LessOrEqual(t, ttft+evaluation, total, "the end-of-stream pass comes after the first token")
	assert.GreaterOrEqual(t, msOf(t, rec.OverheadResponseMS, "response filters"), 2*evaluation, "the hold and the end-of-stream pass")
	assertBetween(t, clock.vendorTook(t, 2)-h.heldWithin(rec, h.timingFor("/llm/stream/").landmarks().HeldBeforeFirstToken, 2*evaluation), provider, total-requestFilter-2*evaluation, "provider ttft")
	// The response guardrail's end-of-stream evaluation counts in the
	// response filter time too, so the phases still add up.
	assertPhasesAddUp(t, rec, clock.vendorTook(t, 2)+requestFilter+2*evaluation)
}

// A response guardrail that only evaluates the whole stream at its end
// (one slow final check, 500 ms): the caller gets the first token at once,
// the check holds the stream's end, and it counts in the response filter
// time, so the phases add up.
func TestPerformanceRecord_FinalResponseCheck(t *testing.T) {
	final := slowGuardrail(500*time.Millisecond, true)
	final.Config["stream"] = map[string]any{"evaluate_every_chars": 1 << 20}
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(slowAnthropic(100*time.Millisecond)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{final}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, _ := h.recordedExchange()

	const check = 500 * time.Millisecond
	total := time.Duration(rec.TotalTimeMS) * time.Millisecond
	assert.LessOrEqual(t, msOf(t, rec.TTFTMS, "ttft")+check, total, "no hold at the first token")
	assertBetween(t, check, msOf(t, rec.OverheadResponseMS, "response filters"), clock.since(t, 0), "the final check")
	held := h.heldWithin(rec, h.timingFor("/llm/stream/").landmarks().HeldInProvider, check)
	assertBetween(t, clock.vendorTook(t, -1)-held, msOf(t, rec.ProviderMS, "provider"), total-check, "the check is not the provider's")
	assertPhasesAddUp(t, rec, clock.vendorTook(t, -1)+check)
}

// assertProviderSplit: the provider time is its TTFT plus its generation
// time, plus the few events after the last token (within tail). late is how
// long after the upstream's end the last token's read was noted, if at all.
func assertProviderSplit(t *testing.T, rec models.LLMChatRecord, tail, late time.Duration) {
	t.Helper()
	provider := msOf(t, rec.ProviderMS, "provider")
	split := msOf(t, rec.ProviderTTFTMS, "provider ttft") + msOf(t, rec.GenerationMS, "generation")
	assert.LessOrEqual(t, split, provider+late+2*time.Millisecond, "provider ttft + generation %v exceed the provider time %v", split, provider)
	assert.GreaterOrEqual(t, split, provider-tail-2*time.Millisecond, "provider ttft + generation %v, provider %v", split, provider)
}

// stampFromReads stamps a record from a stream as its read loop takes it:
// each step is a read at its offset from the send carrying k, or (hold) a
// response filter evaluation of that length the loop waits for before its
// next read. The upstream ends at done.
func stampFromReads(t *testing.T, done time.Duration, steps ...any) models.LLMChatRecord {
	t.Helper()
	sent := time.Now().Add(-time.Hour)
	timing := newStreamTiming(sent)
	timing.markStreaming()
	timing.markUpstreamSent(sent)
	for _, s := range steps {
		switch v := s.(type) {
		case time.Duration: // a hold
			timing.endResponseFilters(time.Now().Add(-v))
		case upstreamRead:
			timing.markFirstChunk(sent.Add(v.at))
			timing.markProvider(v.k, sent.Add(v.at))
		}
	}
	timing.markUpstreamDone(sent.Add(done))
	r := httptest.NewRequest(http.MethodPost, "/llm/stream/x/v1/chat/completions", nil)
	rec := models.LLMChatRecord{}
	stampChatTimings(&rec, r.WithContext(withStreamTiming(r.Context(), timing)))
	return rec
}

// upstreamRead is a step of stampFromReads: a read at offset at carrying k.
type upstreamRead struct {
	at time.Duration
	k  tokenMask
}

func read(at time.Duration, k tokenMask) upstreamRead { return upstreamRead{at, k} }

// Response filter holds are gateway time: the provider TTFT leaves out
// those before the first token's read, the generation time those after it,
// as the provider time leaves out both (yve1.75). The values are those LP13
// recorded with the holds counted in.
func TestPerformanceRecord_HoldsNotProviderLandmarks(t *testing.T) {
	const hold = 500 * time.Millisecond
	t.Run("one hold on the first text pass", func(t *testing.T) {
		// The text starts at 200 ms and the rest follows at once, but is
		// read only once the hold ends.
		rec := stampFromReads(t, 702*time.Millisecond,
			read(time.Millisecond, 0), read(200*time.Millisecond, tokAnswerAll), hold,
			read(701*time.Millisecond, tokAnswerAll))
		assertNear(t, 200*time.Millisecond, msOf(t, rec.ProviderTTFTMS, "provider ttft"), 2*time.Millisecond, "provider ttft")
		assert.LessOrEqual(t, msOf(t, rec.GenerationMS, "generation"), 2*time.Millisecond, "the rest came at once; was 501 ms")
		assertNear(t, 202*time.Millisecond, msOf(t, rec.ProviderMS, "provider"), 2*time.Millisecond, "provider")
		assertProviderSplit(t, rec, time.Millisecond, 0)
	})
	t.Run("holds on chunk 0, the role chunk and the first text", func(t *testing.T) {
		// chunk_index stays 0 until bytes are released, so the filter
		// holds on the role chunk and again on the first text. The text
		// arrives at 200 ms, during the first hold, and is read when the
		// hold ends (501 ms). The read loop cannot see when it arrived, so
		// the whole hold is left out and the provider TTFT reads ~1 ms,
		// not the true 200 ms: an undercount, never the hold
		// (midsommar-clean-yve1.77 would make it exact).
		rec := stampFromReads(t, 1003*time.Millisecond,
			read(time.Millisecond, 0), hold, read(501*time.Millisecond, tokAnswerAll), hold,
			read(1002*time.Millisecond, tokAnswerAll))
		providerTTFT := msOf(t, rec.ProviderTTFTMS, "provider ttft")
		assert.LessOrEqual(t, providerTTFT, 200*time.Millisecond, "at most the true provider TTFT")
		assert.Less(t, providerTTFT, hold, "the hold is not in the provider TTFT; was 501 ms")
		assert.LessOrEqual(t, providerTTFT, 2*time.Millisecond, "the hold before the text's read is left out")
		assert.LessOrEqual(t, msOf(t, rec.GenerationMS, "generation"), 2*time.Millisecond, "was 501 ms")
		assert.LessOrEqual(t, msOf(t, rec.ProviderMS, "provider"), 4*time.Millisecond, "provider")
		assertProviderSplit(t, rec, time.Millisecond, 0)
	})
}

// holdOnceFlagger holds its first evaluation after holdOnceArmed is set for
// holdOnceDelay, and passes every evaluation.
type holdOnceFlagger struct{}

var (
	holdOnceArmed    atomic.Bool
	registerHoldOnce sync.Once
)

const holdOnceDelay = 500 * time.Millisecond

func (holdOnceFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (holdOnceFlagger) Classify(context.Context, guardrails.Input) (guardrails.Verdict, error) {
	if holdOnceArmed.CompareAndSwap(true, false) {
		time.Sleep(holdOnceDelay)
	}
	return guardrails.Verdict{}, nil
}

// Through the proxy: a response guardrail that holds once, 500 ms, on the
// first pass carrying text, of a stream whose text starts at 200 ms and
// then comes at once. The hold is response filter time, not the provider's
// generation time (it was ~500 ms: output speed read 38 tok/s for 20
// tokens).
func TestPerformanceRecord_HoldNotGeneration(t *testing.T) {
	registerHoldOnce.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_hold_once", DisplayName: "hold once", OpenDetectors: true})
		guardrails.RegisterFactory("test_hold_once", func(guardrails.Config) (guardrails.Provider, error) {
			return holdOnceFlagger{}, nil
		})
	})
	events := []any{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		200 * time.Millisecond,
	}
	for range 20 {
		events = append(events, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"tok \"}}\n\n")
	}
	events = append(events,
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":20}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(pacedSSE("text/event-stream", events...)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{{Name: "hold-once", Kind: models.FilterKindGuardrail, ResponseFilter: true, Config: models.JSONMap{
			"provider": "test_hold_once", "detectors": []any{map[string]any{"name": "x"}}, "on_detect": "block", "timeout_ms": noTimeoutMs,
			"stream": map[string]any{"evaluate_every_chars": 1},
		}}}
	})
	holdOnceArmed.Store(true)
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, _ := h.recordedExchange()

	total := time.Duration(rec.TotalTimeMS) * time.Millisecond
	lm := h.timingFor("/llm/stream/").landmarks()
	assertBetween(t, clock.vendorTook(t, 2)-h.heldWithin(rec, lm.HeldBeforeFirstToken, holdOnceDelay), msOf(t, rec.ProviderTTFTMS, "provider ttft"), total-holdOnceDelay, "provider ttft")
	assert.GreaterOrEqual(t, msOf(t, rec.OverheadResponseMS, "response filters"), holdOnceDelay, "the hold")
	assert.GreaterOrEqual(t, msOf(t, rec.TTFTMS, "ttft")-msOf(t, rec.ProviderTTFTMS, "provider ttft"), holdOnceDelay, "the caller waited for the hold")
	// The hold is not generation time: with it in, the split exceeds the
	// provider's time, or that and the hold the total.
	assertProviderSplit(t, rec, clock.since(t, 21), max(0, lm.LastTokenAt.Sub(lm.UpstreamDoneAt))) // 21: the last text
	assertPhasesAddUp(t, rec, clock.vendorTook(t, 2)+holdOnceDelay)
}

// A non-streaming request: streaming false, no streaming-only values, the
// end-to-end latency, the provider time and the overheads set.
func TestPerformanceRecord_NonStreaming(t *testing.T) {
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(serveOpenAIText("hello")), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{slowGuardrail(300*time.Millisecond, false)}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/rest/primary/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, logs := h.recordedExchange()

	require.NotNil(t, rec.Streaming)
	assert.False(t, *rec.Streaming)
	assert.Nil(t, rec.TTFTMS)
	assert.Nil(t, rec.FirstAnswerMS)
	assert.Nil(t, rec.ProviderTTFTMS)
	assert.Nil(t, rec.GenerationMS)
	assert.Positive(t, rec.TotalTimeMS)
	msOf(t, rec.ProviderMS, "provider")
	assertBetween(t, 300*time.Millisecond, msOf(t, rec.OverheadFiltersMS, "filters"), clock.beforeVendor(), "request filters")
	assert.Equal(t, int64(0), *rec.OverheadResponseMS, "no response filters")
	assertPhasesAddUp(t, rec, 300*time.Millisecond)

	require.Len(t, logs, 1)
	assert.Equal(t, "gpt-4o", *logs[0].RequestedModel)
	assert.False(t, *logs[0].GatewayRefused)
}

// Thinking after 300 ms and the answer 1.7 s after the caller has it: the first
// token is the thinking, the first answer token the text.
func TestPerformanceRecord_Reasoning(t *testing.T) {
	const thinking = 1700 * time.Millisecond
	var h *failoverHarness
	clock := &callClock{}
	serve := clock.vendor(pacedSSE("text/event-stream",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n",
		300*time.Millisecond,
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Hmm\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		func() {
			awaitStep(t, "the caller's first token", func() bool { return h.timingFor("/llm/stream/").callerFirstToken.Load() != 0 })
		},
		thinking,
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	h = newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	rec, _ := h.recordedExchange()

	assertBetween(t, clock.vendorTook(t, 2), msOf(t, rec.TTFTMS, "ttft"), clock.whole()-thinking, "ttft")
	assertBetween(t, msOf(t, rec.TTFTMS, "ttft")+thinking, msOf(t, rec.FirstAnswerMS, "first answer"), clock.whole(), "first answer")
	assertBetween(t, thinking, msOf(t, rec.GenerationMS, "generation"), clock.since(t, 2), "generation: first token to last")
}

// On the translating bridges the chat record is the inner hop's, but its
// caller side, its end-to-end latency and the outer hop's translation are
// the outer hop's.
func TestPerformanceRecord_TranslatedPaths(t *testing.T) {
	const delay = 300 * time.Millisecond
	check := func(t *testing.T, rec models.LLMChatRecord, clock *callClock) {
		t.Helper()
		require.NotNil(t, rec.Streaming)
		assert.True(t, *rec.Streaming)
		assertBetween(t, clock.vendorTook(t, 1), msOf(t, rec.TTFTMS, "ttft"), clock.whole(), "ttft")
		assertBetween(t, clock.vendorTook(t, 1), msOf(t, rec.ProviderTTFTMS, "provider ttft"), clock.whole(), "provider ttft")
		msOf(t, rec.OverheadTranslateMS, "translate")
		assert.GreaterOrEqual(t, time.Duration(rec.TotalTimeMS)*time.Millisecond, msOf(t, rec.TTFTMS, "ttft"), "the caller's end-to-end")
		assertPhasesAddUp(t, rec, clock.vendorTook(t, -1))
	}

	t.Run("/ai/ openai", func(t *testing.T) {
		clock := &callClock{}
		serve := clock.vendor(pacedSSE("text/event-stream",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n",
			delay,
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\n",
			"data: [DONE]\n\n"))
		h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
		})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/ai/primary/v1/chat/completions", openAIStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		rec, _ := h.recordedExchange()
		check(t, rec, clock)
	})

	bedrockReply := func(t *testing.T) http.HandlerFunc {
		return pacedSSE("application/vnd.amazon.eventstream",
			bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"}),
			delay,
			bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "Hello"}}),
			bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0}),
			bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}),
			bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 3, "outputTokens": 1}}))
	}
	t.Run("/ai/ bedrock bridge", func(t *testing.T) {
		clock := &callClock{}
		h := bedrockHarness(t, &bedrockRecorder{handler: clock.vendor(bedrockReply(t))})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/ai/primary/v1/chat/completions", `{"model":"anthropic.claude-3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		rec, _ := h.recordedExchange()
		check(t, rec, clock)
	})
	t.Run("/anthropic/ bedrock bridge", func(t *testing.T) {
		clock := &callClock{}
		h := bedrockHarness(t, &bedrockRecorder{handler: clock.vendor(bedrockReply(t))})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/anthropic/primary/v1/messages", anthropicStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		rec, _ := h.recordedExchange()
		check(t, rec, clock)
	})
	t.Run("native bedrock stream", func(t *testing.T) {
		clock := &callClock{}
		h := bedrockHarness(t, &bedrockRecorder{handler: clock.vendor(bedrockReply(t))})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.postBedrock("/llm/stream/primary/model/anthropic.claude-3/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		rec, logs := h.recordedExchange()
		require.NotNil(t, rec.Streaming)
		assert.True(t, *rec.Streaming)
		assertBetween(t, clock.vendorTook(t, 1), msOf(t, rec.TTFTMS, "ttft"), clock.whole(), "ttft")
		assertBetween(t, clock.vendorTook(t, 1), msOf(t, rec.ProviderTTFTMS, "provider ttft"), clock.whole(), "provider ttft")
		assert.Nil(t, rec.OverheadTranslateMS)
		assertPhasesAddUp(t, rec, clock.vendorTook(t, -1))
		require.Len(t, logs, 1)
		require.NotNil(t, logs[0].RequestedModel)
		assert.Equal(t, "anthropic.claude-3", *logs[0].RequestedModel)
		assert.False(t, *logs[0].GatewayRefused)
	})
}

// The gateway's own refusal is marked as such; a provider's error is not.
func TestPerformanceRecord_GatewayRefused(t *testing.T) {
	t.Run("request guardrail block", func(t *testing.T) {
		h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{blockingGuardrail("block")}
		})
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"API_KEY=SECRET"}]}`)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
		waitForProxyLog(t, h.db, h.app.ID, http.StatusBadRequest)
		h.proxy.waitForAnalyzers()
		logs := h.proxyLogs()
		require.Len(t, logs, 1)
		require.NotNil(t, logs[0].GatewayRefused)
		assert.True(t, *logs[0].GatewayRefused)
		assert.Equal(t, "gpt-4o", *logs[0].RequestedModel)
	})
	t.Run("provider error", func(t *testing.T) {
		h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
		}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
		})
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusInternalServerError, resp.StatusCode, string(body))
		waitForProxyLog(t, h.db, h.app.ID, http.StatusInternalServerError)
		h.proxy.waitForAnalyzers()
		logs := h.proxyLogs()
		require.Len(t, logs, 1)
		require.NotNil(t, logs[0].GatewayRefused)
		assert.False(t, *logs[0].GatewayRefused, "the provider answered")
	})
}

// A proxy log row says which router sent the attempt, by its id.
func TestPerformanceRecord_RouterID(t *testing.T) {
	t.Parallel()
	h := newRouterHarness(t, routerHarnessOpts{grantRouter: true})
	resp, body := h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/big", false))
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	waitForProxyLog(t, h.db, h.app.ID, http.StatusOK)
	logs := h.proxyLogs()
	require.Len(t, logs, 1)
	require.NotNil(t, logs[0].RouterID)
	assert.Equal(t, h.router.ID, *logs[0].RouterID)
	require.NotNil(t, logs[0].RequestedModel)
	assert.Equal(t, "gpt-4o", *logs[0].RequestedModel, "the model the chosen LLM was asked for")
	assert.False(t, *logs[0].GatewayRefused)
}

// A request without a timing (native batch usage, recorded after the
// request has gone) gets no timings; an inner hop's analysis waits for its
// outer hop to finish.
func TestPerformanceRecord_NoTiming(t *testing.T) {
	rec := &models.LLMChatRecord{}
	stampChatTimings(rec, nil)
	r, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "/llm/rest/x/v1/batches", strings.NewReader("{}"))
	stampChatTimings(rec, r)
	assert.Nil(t, rec.Streaming)
	assert.Nil(t, rec.ProviderMS)
	assert.Nil(t, rec.OverheadAuthMS)

	l := &models.ProxyLog{ResponseCode: http.StatusTooManyRequests}
	applyAttemptMarkers(l, r.Context())
	assert.Nil(t, l.GatewayRefused, "not recorded without a timing")

	inner := newStreamTiming(time.Now())
	inner.outer = newStreamTiming(time.Now())
	go func() {
		time.Sleep(20 * time.Millisecond)
		inner.outer.finish(time.Now())
	}()
	start := time.Now()
	inner.waitOuter()
	assert.False(t, time.Unix(0, inner.outer.doneAt.Load()).IsZero(), "woken by the outer hop's finish")
	assert.Less(t, time.Since(start), time.Second)
}

// On Postgres the recorded values and NULLs survive the write as they were
// stamped: a measured 0 stays 0, an unmeasured value stays NULL.
func TestPerformanceRecord_Persisted_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, analytics.Migrate(db))
	ctx, cancel := context.WithCancel(context.Background())
	h := analytics.NewDatabaseHandler(ctx, db)
	t.Cleanup(func() { cancel(); h.Stop() })

	start := time.Now().Add(-time.Second)
	timing := newStreamTiming(start)
	timing.markUpstreamSent(start.Add(100 * time.Millisecond))
	timing.markUpstreamDone(start.Add(900 * time.Millisecond))
	timing.auth.add(0) // ran, took no measurable time
	timing.finish(start.Add(950 * time.Millisecond))
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(withStreamTiming(r.Context(), timing), "model_name", "gpt-4o"))

	rec := &models.LLMChatRecord{LLMID: 1, Name: "gpt-4o", Vendor: "openai", AppID: 1, TimeStamp: time.Now(), RequestID: "perf-pg"}
	stampChatTimings(rec, r)
	l := &models.ProxyLog{LLMID: 1, AppID: 1, ResponseCode: http.StatusOK, TimeStamp: time.Now(), RequestID: "perf-pg"}
	applyAttemptMarkers(l, r.Context())
	routerID := uint(7)
	l.RouterID = &routerID
	h.RecordProxyLog(ctx, l)
	h.RecordChatRecord(ctx, rec)

	var got models.LLMChatRecord
	var log models.ProxyLog
	require.Eventually(t, func() bool {
		return db.Where("request_id = ?", "perf-pg").First(&got).Error == nil &&
			db.Where("request_id = ?", "perf-pg").First(&log).Error == nil
	}, 10*time.Second, 20*time.Millisecond)

	require.NotNil(t, got.Streaming)
	assert.False(t, *got.Streaming)
	assert.Nil(t, got.TTFTMS)
	assert.Nil(t, got.FirstAnswerMS)
	assert.Nil(t, got.ProviderTTFTMS)
	assert.Nil(t, got.GenerationMS)
	assert.Nil(t, got.OverheadTranslateMS)
	require.NotNil(t, got.ProviderMS)
	assert.Equal(t, int64(800), *got.ProviderMS)
	require.NotNil(t, got.OverheadAuthMS)
	assert.Equal(t, int64(0), *got.OverheadAuthMS)
	assert.Equal(t, 950, got.TotalTimeMS)

	require.NotNil(t, log.RequestedModel)
	assert.Equal(t, "gpt-4o", *log.RequestedModel)
	require.NotNil(t, log.GatewayRefused)
	assert.False(t, *log.GatewayRefused)
	require.NotNil(t, log.RouterID)
	assert.Equal(t, uint(7), *log.RouterID)
}
