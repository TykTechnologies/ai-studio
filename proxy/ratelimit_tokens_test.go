package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Recorded response bodies per vendor shape, buffered and streamed, with the
// tokens a token rule counts for them, as the Rate Limiter plugin counted
// them: the vendor's input as reported (OpenAI's and Google's include their
// cached prompt tokens) plus output; cache reads and writes reported beside
// the input (Anthropic, Bedrock) are not added.
var tokenShapes = []struct {
	name   string
	vendor models.Vendor
	path   string
	body   string
	stream bool
	want   int
}{
	{"openai", models.OPENAI, "/llm/rest/x/v1/chat/completions",
		`{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":12,"total_tokens":42}}`,
		false, 42},
	{"openai cached", models.OPENAI, "/llm/rest/x/v1/chat/completions",
		`{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":80}}}`,
		false, 120},
	{"openai stream", models.OPENAI, "/llm/stream/x/v1/chat/completions",
		`{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`,
		true, 15},
	{"anthropic", models.ANTHROPIC, "/llm/rest/x/v1/messages",
		`{"id":"msg","type":"message","role":"assistant","model":"claude-3","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":150,"output_tokens":60,"cache_creation_input_tokens":100,"cache_read_input_tokens":50}}`,
		false, 210},
	{"anthropic stream", models.ANTHROPIC, "/llm/stream/x/v1/messages",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-3\",\"content\":[],\"usage\":{\"input_tokens\":20,\"output_tokens\":1,\"cache_read_input_tokens\":15}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":10}}\n\n",
		true, 30},
	{"google", models.GOOGLEAI, "/llm/rest/x/v1beta/models/gemini-2.5-flash:generateContent",
		`{"candidates":[{"content":{"parts":[{"text":"Hello"}]}}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":10,"totalTokenCount":50},"modelVersion":"gemini-2.5-flash"}`,
		false, 50},
	{"google cached", models.GOOGLEAI, "/llm/rest/x/v1beta/models/gemini-2.5-flash:generateContent",
		`{"candidates":[{"content":{"parts":[{"text":"Hello"}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":10,"totalTokenCount":110},"modelVersion":"gemini-2.5-flash"}`,
		false, 110},
	{"google stream", models.GOOGLEAI, "/llm/stream/x/v1beta/models/gemini-2.5-flash:streamGenerateContent",
		`[{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]},{"candidates":[{"content":{"parts":[{"text":"!"}]}}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":10},"modelVersion":"gemini-2.5-flash"}]`,
		true, 10},
	{"vertex", models.VERTEX, "/llm/rest/x/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-flash:generateContent",
		`{"candidates":[{"content":{"parts":[{"text":"Hello"}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"totalTokenCount":20}}`,
		false, 20},
	{"vertex cached", models.VERTEX, "/llm/rest/x/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-flash:generateContent",
		`{"candidates":[{"content":{"parts":[{"text":"Hello"}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":10,"totalTokenCount":110}}`,
		false, 110},
	{"vertex stream", models.VERTEX, "/llm/stream/x/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-flash:streamGenerateContent",
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\r\n\r\n" +
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"!\"}]}}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":1}}\r\n\r\n",
		true, 8},
	{"vertex stream cached", models.VERTEX, "/llm/stream/x/v1/projects/p/locations/l/publishers/google/models/gemini-2.5-flash:streamGenerateContent",
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":100,\"cachedContentTokenCount\":60,\"candidatesTokenCount\":10,\"totalTokenCount\":110}}\r\n\r\n",
		true, 110},
	{"bedrock", models.BEDROCK, "/llm/rest/x/model/anthropic.claude-3/converse",
		`{"output":{"message":{"role":"assistant","content":[{"text":"Paris."}]}},"stopReason":"end_turn","usage":{"inputTokens":12,"outputTokens":3,"totalTokens":19,"cacheReadInputTokens":4}}`,
		false, 15},
	{"bedrock stream", models.BEDROCK, "/llm/stream/x/model/anthropic.claude-3/converse-stream",
		"data: {\"type\":\"contentBlockDelta\",\"contentBlockIndex\":0,\"delta\":{\"text\":\"Hello\"}}\n\n" +
			"data: {\"type\":\"metadata\",\"usage\":{\"inputTokens\":10,\"outputTokens\":5,\"totalTokens\":15}}\n\n",
		true, 15},
}

// A token rule: the request that crosses the limit completes (its tokens are
// known only after it), the next is refused. Counted through the analysis
// every /llm/ response goes through, for each vendor's recorded shape.
func TestRateLimitTokens_CountedPerVendorShape(t *testing.T) {
	t.Parallel()
	db, recorder := setupParallelTest(t)
	service := services.NewService(db)
	for _, tc := range tokenShapes {
		t.Run(tc.name, func(t *testing.T) {
			store := ratelimit.NewMemoryStore()
			t.Cleanup(func() { _ = store.Close() })
			lim := ratelimit.New(store, true)
			rule := rlRule("tpm", ratelimit.LimitTokens, tc.want)
			rules := []ratelimit.Rule{rule}
			llm := &models.LLM{ID: 7, Name: "x", Vendor: tc.vendor}
			app := &models.App{ID: 3, UserID: 1}

			res := lim.Evaluate(context.Background(), rules, ratelimit.Request{AppID: app.ID})
			require.Equal(t, ratelimit.Allow, res.Decision)
			ctx := context.WithValue(analytics.WithHandler(context.Background(), recorder), rateLimitResultKey{}, res)
			r := httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)
			if tc.stream {
				AnalyzeStreamingResponse(service, llm, app, http.StatusOK, []byte(tc.body), nil, r, nil, time.Now(), "")
			} else {
				AnalyzeResponse(service, llm, app, http.StatusOK, []byte(tc.body), nil, r)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}
				require.NoError(t, setTokensUsedHeader(resp, string(tc.vendor), 1<<20))
				assert.Equal(t, fmt.Sprint(tc.want), resp.Header.Get("X-RateLimit-Tokens-Used"), "the header says what was counted")
			}

			next := lim.Evaluate(context.Background(), rules, ratelimit.Request{AppID: app.ID})
			assert.Equal(t, ratelimit.Refuse, next.Decision, "%d tokens counted against a limit of %d", tc.want, tc.want)
			// One token fewer would have allowed it: exactly want were counted
			rule.LimitValue = tc.want + 1
			assert.Equal(t, ratelimit.Allow, lim.Evaluate(context.Background(), []ratelimit.Rule{rule}, ratelimit.Request{AppID: app.ID}).Decision)
		})
	}
}

// serveOpenAIWithUsage answers a stream with a final usage chunk (as OpenAI
// does with stream_options.include_usage), and a buffered call as
// serveOpenAIText does: 11 tokens either way.
func serveOpenAIWithUsage(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if !strings.Contains(string(body), `"stream":true`) {
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		serveOpenAIText("answer")(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: " + openAIChunk("hi", nil) + "\n\n"))
	stop := "stop"
	_, _ = w.Write([]byte("data: " + openAIChunk("", &stop) + "\n\n"))
	_, _ = w.Write([]byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":5,"total_tokens":11}}` + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}

// The tokens are counted once, on the /llm/ hop that was checked, also when
// /ai/ analyses the response on its own hop as well. A buffered response
// says how many it used, through /ai/ too: its inner hop streams and sends
// the count as a trailer, which the bridge sets on its buffered answer. A
// streamed response cannot (its headers went out first).
func TestRateLimitTokens_CountedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, body string
		tokensUsed       string
	}{
		{"llm rest", "/llm/rest/primary/v1/chat/completions", failoverChatBody, "11"},
		{"llm stream", "/llm/stream/primary/v1/chat/completions", failoverStreamBody, ""},
		{"ai", "/ai/primary/v1/chat/completions", failoverChatBody, "11"},
		{"unified v1", "/v1/chat/completions", `{"model":"primary/gpt-4o","messages":[{"role":"user","content":"hi"}]}`, "11"},
		{"ai stream", "/ai/primary/v1/chat/completions", failoverStreamBody, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIWithUsage, serveOpenAIText("never"), noFailover)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("tpm", ratelimit.LimitTokens, 100))
			h.proxy.SetRateLimiter(rl)

			resp, body := h.post(tc.path, tc.body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
			assert.Equal(t, "100", resp.Header.Get("X-RateLimit-Remaining"))
			assert.Equal(t, tc.tokensUsed, resp.Header.Get("X-RateLimit-Tokens-Used"))

			// The analysis runs after the response. Read the counter through
			// the limiter: a token rule's check adds nothing, so polling it
			// cannot change what it reads (a request through the gateway
			// would add its own tokens).
			remaining := func() string {
				return rl.lim.Evaluate(context.Background(), []ratelimit.Rule{rlRule("tpm", ratelimit.LimitTokens, 100)},
					ratelimit.Request{}).Headers["X-RateLimit-Remaining"]
			}
			require.Eventually(t, func() bool { return remaining() != "100" }, 5*time.Second, 20*time.Millisecond, "no tokens counted")
			h.proxy.waitForAnalyzers() // every hop's analysis is done
			assert.Equal(t, "89", remaining(), "11 tokens counted once")
		})
	}
}

// Through a Model Router, a buffered answer carries the routed LLM's count.
func TestRateLimitTokens_TokensUsedThroughARouter(t *testing.T) {
	t.Parallel()
	usage := newFakeVendor(t, serveOpenAIWithUsage)
	h := newRouterHarness(t, routerHarnessOpts{grantRouter: true, mutate: func(h *routerHarness) {
		h.big.APIEndpoint = usage.server.URL
		require.NoError(t, h.db.Save(h.big).Error)
	}})
	rl := newTestLimiter(t, true, nil)
	rl.set(h.big.ID, rlRule("tpm", ratelimit.LimitTokens, 100))
	h.proxy.SetRateLimiter(rl)

	resp, body := h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/big", false))
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	assert.Equal(t, "11", resp.Header.Get("X-RateLimit-Tokens-Used"))
	assert.Equal(t, "100", resp.Header.Get("X-RateLimit-Remaining"))
}

// A refusal is recorded as a gateway decision: a ProxyLog row with the 429,
// and an agent-trace rate_limit block event naming the rule, whatever the
// rule is called (one named "budget" is still a rate limit).
func TestRateLimitRefusal_LoggedAndTraced(t *testing.T) {
	for _, name := range []string{"rpm", "budget"} {
		t.Run(name, func(t *testing.T) { testRateLimitRefusalLoggedAndTraced(t, name) })
	}
}

func testRateLimitRefusalLoggedAndTraced(t *testing.T, name string) {
	sink := withCapture(t)
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	rl := newTestLimiter(t, true, nil)
	rule := rlRule("rpm", ratelimit.LimitRequests, 1)
	rule.Name = name
	rl.set(h.primary.ID, rule)
	h.proxy.SetRateLimiter(rl)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	resp, body = h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "body: %s", body)

	var ev *agenttrace.Event
	require.Eventually(t, func() bool {
		for _, e := range sink.llmEvents() {
			if e.HTTPStatus == http.StatusTooManyRequests {
				ev = e
			}
		}
		return ev != nil
	}, 5*time.Second, 10*time.Millisecond, "the refusal's event")
	blocks := gatewayEvents(ev, agenttrace.GatewayEventRateLimit)
	require.Len(t, blocks, 1)
	assert.Empty(t, gatewayEvents(ev, agenttrace.GatewayEventBudget))
	assert.Equal(t, agenttrace.OutcomeBlock, blocks[0].Outcome)
	assert.Equal(t, name, blocks[0].Name)
	assert.Equal(t, "Rate limit exceeded: "+name, blocks[0].Detail)
	assert.Equal(t, agenttrace.StatusError, ev.Status)
	assert.Equal(t, "policy_rate_limit", ev.ErrorType)

	require.Eventually(t, func() bool {
		var n int64
		h.db.Model(&models.ProxyLog{}).Where("app_id = ? AND response_code = ?", h.app.ID, http.StatusTooManyRequests).Count(&n)
		return n == 1
	}, 5*time.Second, 20*time.Millisecond, "a ProxyLog row for the 429")
	var row models.ProxyLog
	require.NoError(t, h.db.Where("app_id = ? AND response_code = ?", h.app.ID, http.StatusTooManyRequests).First(&row).Error)
	assert.Contains(t, row.ResponseBody, "Rate limit exceeded: "+name)
}

// The refusal metric: aistudio_policy_blocks_total{rule_name=<rule>,
// block_type="rate_limit"}.
func TestRateLimitRefusal_Metric(t *testing.T) {
	requireSerial(t)
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	rl := newTestLimiter(t, true, nil)
	rl.set(h.primary.ID, rlRule("per-app-rpm", ratelimit.LimitRequests, 1))
	h.proxy.SetRateLimiter(rl)
	metrics.Init()

	h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	resp, _ := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	body := scrapePrometheusMetrics(t)
	var found bool
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "aistudio_policy_blocks_total{") &&
			strings.Contains(line, `rule_name="per-app-rpm"`) && strings.Contains(line, `block_type="rate_limit"`) {
			found = true
		}
	}
	assert.True(t, found, "no rate_limit policy block for the rule in:\n%s", body)
}
