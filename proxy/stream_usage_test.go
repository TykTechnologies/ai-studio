package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The whole events of a cut stream are read as a complete stream; the
// event cut off mid-way is left out.
func TestWholeEvents(t *testing.T) {
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"one \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"two\"}}]}\n\ndata: {\"choices\":[{\"del"
	whole, text := wholeEvents([]byte(sse), "text/event-stream", "openai")
	assert.Equal(t, "one two", text)
	assert.True(t, strings.HasSuffix(string(whole), "\"two\"}}]}\n\n"), string(whole))

	arr := "[{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"one\"}]}}]}\n,\r\n{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\" two\"}]}}],\"usageMetadata\":{\"promptTokenCount\":4}}\n,{\"cand"
	whole, text = wholeEvents([]byte(arr), "application/json", "google_ai")
	assert.Equal(t, "one two", text)
	assert.True(t, strings.HasPrefix(string(whole), "[{") && strings.HasSuffix(string(whole), "}]"), string(whole))

	whole, text = wholeEvents(nil, "text/event-stream", "openai")
	assert.Empty(t, whole)
	assert.Empty(t, text)
}

func TestWithEstimatedUsage(t *testing.T) {
	req := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"Tell me a story about a dragon"}]}`)

	// No usage at all: both estimated.
	got, est := withEstimatedUsage(nil, req, "Once upon a time", true, true)
	require.True(t, est)
	assert.Positive(t, got.GetPromptTokens())
	assert.Positive(t, got.GetResponseTokens())

	// The vendor's prompt count (Anthropic's message_start) is kept.
	got, est = withEstimatedUsage(&responses.GenericResponse{Model: "m", PromptTokens: 42, Choices: 1}, req, "Once", true, true)
	require.True(t, est)
	assert.Equal(t, 42, got.GetPromptTokens())
	assert.Positive(t, got.GetResponseTokens())
	assert.Equal(t, "m", got.GetModel())

	// Reasoning tokens the vendor reported are kept with its completion
	// count, and dropped with an estimated one.
	seven := 7
	got, est = withEstimatedUsage(&responses.GenericResponse{CompletionTokens: 9, ReasoningTokens: &seven}, req, "", true, true)
	require.True(t, est)
	assert.Equal(t, &seven, models.ReasoningTokens(got))
	got, _ = withEstimatedUsage(&responses.GenericResponse{ReasoningTokens: &seven}, req, "Once", true, true)
	assert.Nil(t, models.ReasoningTokens(got))

	// Full usage: unchanged.
	full := &responses.GenericResponse{PromptTokens: 5, CompletionTokens: 7}
	got, est = withEstimatedUsage(full, req, "text", true, true)
	assert.False(t, est)
	assert.Same(t, full, got)

	// Nothing generated yet: only the prompt.
	got, est = withEstimatedUsage(nil, req, "", true, true)
	require.True(t, est)
	assert.Zero(t, got.GetResponseTokens())
}

// Inline binary content is not counted as prompt text.
func TestRequestText_SkipsInlineBinary(t *testing.T) {
	b64 := strings.Repeat("QUJD", 10000)
	body := `{"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64 + `"}},` +
		`{"type":"image","source":{"type":"base64","data":"` + b64 + `"}}]}]}`
	text := requestText([]byte(body))
	assert.Contains(t, text, "what is this")
	assert.NotContains(t, text, "QUJD")
	assert.Less(t, estimateTokens(text), 50)

	// Long text without ASCII spaces is text, not binary: CJK has no
	// spaces, and other whitespace (NBSP) is not a space either.
	cjk := strings.Repeat("这是一个很长的中文提示，用来测试估算。", 50)
	nbsp := strings.Repeat("word\u00a0", 2400)
	for name, v := range map[string]string{"cjk": cjk, "nbsp": nbsp, "base64 url-safe short": "QUJD-_"} {
		body := `{"messages":[{"role":"user","content":"` + v + `"}]}`
		assert.Contains(t, requestText([]byte(body)), v, name)
	}
	assert.Greater(t, estimateTokens(requestText([]byte(`{"messages":[{"role":"user","content":"`+cjk+`"}]}`))), 400, "cjk")
	assert.Greater(t, estimateTokens(requestText([]byte(`{"messages":[{"role":"user","content":"`+nbsp+`"}]}`))), 1000, "nbsp")
}

func TestBackgroundResponses(t *testing.T) {
	assert.True(t, backgroundResponses("openai_responses", []byte(`{"background":true}`)))
	assert.False(t, backgroundResponses("openai_responses", []byte(`{"background":false}`)))
	assert.False(t, backgroundResponses("openai_responses", []byte(`not json`)))
	// background is a Responses field: elsewhere a client setting it must
	// not spare its stream the estimate.
	assert.False(t, backgroundResponses("openai", []byte(`{"background":true}`)))
	assert.False(t, backgroundResponses("ollama", []byte(`{"background":true}`)))
}

// holdOpenAfter serves body and then keeps the stream open until the
// caller goes away (or 10s pass): a stream with more to come.
func holdOpenAfter(contentType, body string, closed chan<- time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		closed <- time.Now()
	}
}

// C-M10: a stream a response filter blocks mid-way is charged for what the
// upstream generated, although its usage event never arrived, and the
// upstream is not read on to wait for it.
func TestCutStream_BlockedMidStreamIsCharged(t *testing.T) {
	metrics.Init()
	cases := []struct {
		name, contentType, path, reqBody, body string
		vendor                                 models.Vendor
		// vendorPrompt is the prompt count the stream carried, 0 if none.
		vendorPrompt int
	}{
		{"openai", "text/event-stream", "/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a long story about a dragon"}]}`,
			"data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was \"}}]}\n\ndata: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"a FORBIDDEN dragon\"}}]}\n\n",
			models.OPENAI, 0},
		{"anthropic", "text/event-stream", "/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a long story about a dragon"}]}`,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"gpt-4o\",\"usage\":{\"input_tokens\":42,\"output_tokens\":1}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Once upon a time there was \"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"a FORBIDDEN dragon\"}}\n\n",
			models.ANTHROPIC, 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closed := make(chan time.Time, 1)
			h := newFailoverHarness(t, holdOpenAfter(tc.contentType, tc.body, closed), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
			})
			h.addPrice("gpt-4o", tc.vendor, 0.001)

			start := time.Now()
			resp, body := h.post("/llm/stream/primary"+tc.path, tc.reqBody)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			assert.NotContains(t, string(body), "FORBIDDEN")
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("the upstream was kept open after the block")
			}
			assert.Less(t, time.Since(start), 5*time.Second, "the upstream was read on after the block")

			waitForAnalytics(t, h.db, 1)
			h.proxy.waitForAnalyzers()
			recs := h.chatRecords()
			require.Len(t, recs, 1)
			rec := recs[0]
			if tc.vendorPrompt > 0 {
				assert.Equal(t, tc.vendorPrompt, rec.PromptTokens, "the vendor's prompt count is kept")
			} else {
				assert.Positive(t, rec.PromptTokens, "prompt estimated from the request")
			}
			// More than one token: Anthropic's message_start output_tokens
			// (1) is a placeholder, never the completion (TAS-93 QA round 2).
			assert.Greater(t, rec.ResponseTokens, 1, "completion estimated from the text streamed")
			assert.Positive(t, rec.Cost)

			// The proxy log has its own writer: it can land after the chat record.
			logs := waitForLogs(t, h, 1)
			assert.Equal(t, http.StatusBadRequest, logs[0].ResponseCode)
			assert.Contains(t, logs[0].ResponseBody, "filter_blocked", "the audit body is kept")
		})
	}
	assert.Contains(t, scrapePrometheusMetrics(t), `aistudio_llm_estimated_usage_total{`)
	assert.Contains(t, scrapePrometheusMetrics(t), `reason="blocked"`)
	assert.Regexp(t, `aistudio_llm_estimated_usage_total\{[^}]*reason="blocked"[^}]*vendor="anthropic"`, scrapePrometheusMetrics(t))
}

// TAS-93 QA round 2: an Anthropic stream cut after its text deltas but
// before message_delta reported only message_start's placeholder
// output_tokens (1). The completion is estimated from the text streamed and
// counted in the metric; the prompt keeps message_start's real count.
func TestCutStream_AnthropicPlaceholderOutputIsEstimated(t *testing.T) {
	metrics.Init()
	fin := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"gpt-4o\",\"usage\":{\"input_tokens\":42,\"output_tokens\":1}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Once upon a time there was a dragon who guarded a mountain of gold\"}}\n\n"))
		// The handler returns: a clean close before message_delta.
	}
	h := newFailoverHarness(t, fin, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
	})
	h.addPrice("gpt-4o", models.ANTHROPIC, 0.001)

	resp, body := h.post("/llm/stream/primary/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Equal(t, 42, recs[0].PromptTokens, "the vendor's prompt count is kept")
	assert.Greater(t, recs[0].ResponseTokens, 1, "completion estimated from the text streamed")
	assert.Regexp(t, `aistudio_llm_estimated_usage_total\{[^}]*reason="upstream_error"[^}]*vendor="anthropic"`, scrapePrometheusMetrics(t))
}

// C-M10: an upstream that breaks off mid-stream is charged for what it
// streamed, from an estimate when its usage never came.
func TestCutStream_UpstreamResetIsCharged(t *testing.T) {
	t.Parallel()
	reset := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"}}]}\n\ndata: {\"model\":\"gpt-4o\",\"choi"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // drops the connection
	}
	h := newFailoverHarness(t, reset, serveOpenAIText("never"), noFailover)
	h.breaksOff = true
	h.addPrice("gpt-4o", models.OPENAI, 0.001)

	resp, body := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens)
	assert.Positive(t, recs[0].ResponseTokens)
	assert.Positive(t, recs[0].Cost)
	logs := waitForLogs(t, h, 1)
	assert.Equal(t, http.StatusBadGateway, logs[0].ResponseCode)
}

// A cut stream whose usage did arrive is charged from it, not estimated.
func TestCutStream_VendorUsageWins(t *testing.T) {
	t.Parallel()
	reset := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n" +
			"data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":3,\"total_tokens\":14}}\n\n"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	h := newFailoverHarness(t, reset, serveOpenAIText("never"), noFailover)
	h.breaksOff = true
	resp, _ := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Hi"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Equal(t, 11, recs[0].PromptTokens)
	assert.Equal(t, 3, recs[0].ResponseTokens)
}

// E-L7: usage of a model with no price is counted, and the first time on an
// LLM with a budget the administrators are told, once.
func TestUnpricedModel_NotifiesOnceOnABudgetedLLM(t *testing.T) {
	metrics.Init()
	unpricedNoticed.Clear()
	budget := 100.0
	for _, budgeted := range []bool{true, false} {
		h := newFailoverHarness(t, serveOpenAIText("hello"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			if budgeted {
				primary.MonthlyBudget = &budget
			}
		})
		admin := &models.User{Email: "admin-unpriced@example.com", Name: "admin", IsAdmin: true, NotificationsEnabled: true}
		require.NoError(t, h.db.Create(admin).Error)

		for i := 1; i <= 2; i++ {
			resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			waitForAnalytics(t, h.db, int64(i))
			h.proxy.waitForAnalyzers()
		}
		var notes []models.Notification
		require.NoError(t, h.db.Where("notification_id LIKE ?", "unpriced_model_%").Find(&notes).Error)
		if !budgeted {
			assert.Empty(t, notes, "no budget, no notification")
			continue
		}
		require.Len(t, notes, 1, "one notification for two unpriced calls")
		assert.Equal(t, admin.ID, notes[0].UserID)
		assert.Contains(t, notes[0].Content, `"gpt-4o"`)
		assert.Equal(t, "/admin/model-prices", notes[0].Link)
	}
	body := scrapePrometheusMetrics(t)
	assert.Contains(t, body, `aistudio_llm_unpriced_usage_total{`)
	assert.Contains(t, body, `llm="Primary"`)
}

// C-M10: a caller who hangs up mid-stream, before the vendor's usage event,
// is still charged for what was generated (estimated, reason client_gone),
// and the upstream is not read on.
func TestCutStream_ClientHangsUpIsCharged(t *testing.T) {
	metrics.Init()
	closed := make(chan time.Time, 1)
	first := "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"}}]}\n\n"
	h := newFailoverHarness(t, holdOpenAfter("text/event-stream", first, closed), serveOpenAIText("never"), noFailover)
	h.addPrice("gpt-4o", models.OPENAI, 0.001)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/stream/primary/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a long story about a dragon"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	buf := make([]byte, 16)
	_, err = io.ReadAtLeast(resp.Body, buf, 1) // the first event is on its way
	require.NoError(t, err)
	cancel() // hang up
	resp.Body.Close()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream was kept open after the caller left")
	}
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
	assert.Contains(t, scrapePrometheusMetrics(t), `reason="client_gone"`)
}

// estimatedUsage is how often usage was estimated for the vendor and reason.
func estimatedUsage(t *testing.T, vendor models.Vendor, reason string) (n int) {
	t.Helper()
	m := regexp.MustCompile(`aistudio_llm_estimated_usage_total\{[^}]*reason="` + reason + `"[^}]*vendor="` + string(vendor) + `"[^}]*\} (\d+)`).
		FindStringSubmatch(scrapePrometheusMetrics(t))
	if m != nil {
		n, _ = strconv.Atoi(m[1])
	}
	return n
}

// The metric says why the usage never came: a limit passed, or the client left,
// for Bedrock also between the end of the answer and the usage after it.
func TestCutStream_EstimateReason(t *testing.T) { // not parallel: it counts
	metrics.Init()
	bedrockStop := string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}))
	answered := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, bedrockStop)
		w.(http.Flusher).Flush()
		vendorIdles(w, r)
	}
	for _, tc := range []struct {
		name, route, reason string
		end                 http.HandlerFunc
		leaveAfter          string // "": the client stays until a limit passes
	}{
		{"openai, limit", "native openai", "timeout", vendorIdles, ""},
		{"bedrock, limit", "native bedrock", "timeout", vendorIdles, ""},
		{"openai, client leaves", "native openai", "client_gone", vendorIdles, "hello"},
		{"bedrock, client leaves", "native bedrock", "client_gone", vendorIdles, "hello"},
		{"bedrock, client leaves before the usage", "native bedrock", "client_gone", answered, "messageStop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var route endRoute
			for _, r := range endRoutes() {
				if r.name == tc.route {
					route = r
				}
			}
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, tc.end) })
			before := estimatedUsage(t, h.primary.Vendor, tc.reason)
			if tc.leaveAfter == "" {
				h.limit(500 * time.Millisecond)
				_, _, _ = route.post(h)
			} else {
				h.hangUp(route.path, route.body, tc.leaveAfter, route.auth(h)...)
			}
			assert.Eventually(t, func() bool { return estimatedUsage(t, h.primary.Vendor, tc.reason) == before+1 },
				5*time.Second, 20*time.Millisecond, "one more estimate with reason %s", tc.reason)
		})
	}
}

// TAS-93 QA 1: a stream the upstream closes cleanly before its end event
// (no [DONE], finish_reason, message_stop or usage) was cut short: it is
// charged from an estimate and logged as a failed stream, never at nothing.
func TestEndedStream_CleanCloseBeforeTheEndIsCut(t *testing.T) {
	cases := []struct {
		name, path, reqBody, body string
		vendor                    models.Vendor
	}{
		{"openai", "/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}]}`,
			"data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"}}]}\n\n",
			models.OPENAI},
		{"anthropic", "/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a story"}]}`,
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Once upon a time there was a dragon\"}}\n\n",
			models.ANTHROPIC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics.Init()
			fin := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(tc.body))
				// The handler returns: a clean close, no end event.
			}
			h := newFailoverHarness(t, fin, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			h.addPrice("gpt-4o", tc.vendor, 0.001)

			resp, body := h.post("/llm/stream/primary"+tc.path, tc.reqBody)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

			recs, logs := h.usage()
			require.Len(t, logs, 1)
			require.Len(t, recs, 1)
			assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
			assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
			assert.Positive(t, recs[0].Cost)
			assert.Equal(t, http.StatusBadGateway, logs[0].ResponseCode, "logged as a failed stream")
			assert.Contains(t, scrapePrometheusMetrics(t), `reason="upstream_error"`)
		})
	}
}

// TAS-93 QA 2: an OpenAI stream without stream_options.include_usage ends
// without a usage event. Whether usage is sent is the caller's choice, so
// the stream is charged from an estimate (reason no_usage), not at nothing.
func TestEndedStream_NoUsageIsEstimated(t *testing.T) {
	metrics.Init()
	noUsageStream := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"}}]}\n\n" +
			"data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}
	h := newFailoverHarness(t, noUsageStream, serveOpenAIText("never"), noFailover)
	h.addPrice("gpt-4o", models.OPENAI, 0.001)

	resp, body := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "[DONE]")

	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
	assert.Equal(t, http.StatusOK, logs[0].ResponseCode, "a whole stream")
	assert.Contains(t, scrapePrometheusMetrics(t), `reason="no_usage"`)
}

// background is a Responses field. On another dialect an upstream may ignore
// it, so a client adding it to a stream without usage is still estimated.
func TestEndedStream_BackgroundOutsideResponsesIsEstimated(t *testing.T) {
	metrics.Init()
	noUsageStream := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"))
	}
	h := newFailoverHarness(t, noUsageStream, serveOpenAIText("never"), noFailover)
	h.addPrice("gpt-4o", models.OPENAI, 0.001)

	resp, body := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"background":true,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
}

// A whole stream that reports its usage is charged from it, not estimated.
func TestEndedStream_VendorUsageIsKept(t *testing.T) {
	t.Parallel()
	withUsage := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":3,\"total_tokens\":14}}\n\n" +
			"data: [DONE]\n\n"))
	}
	h := newFailoverHarness(t, withUsage, serveOpenAIText("never"), noFailover)
	resp, _ := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Hi"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1)
	assert.Equal(t, 11, recs[0].PromptTokens)
	assert.Equal(t, 3, recs[0].ResponseTokens)
	assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
}

func TestStreamEnded(t *testing.T) {
	sse := func(events ...string) []byte {
		var b strings.Builder
		for _, e := range events {
			b.WriteString("data: " + e + "\n\n")
		}
		return []byte(b.String())
	}
	cases := []struct {
		name    string
		dialect streamDialect
		ct      string
		stream  []byte
		want    bool
	}{
		{"openai done", "openai", "text/event-stream", sse(`{"choices":[{"delta":{"content":"x"}}]}`, "[DONE]"), true},
		{"openai finish_reason", "openai", "text/event-stream", sse(`{"choices":[{"delta":{},"finish_reason":"length"}]}`), true},
		{"openai cut", "openai", "text/event-stream", sse(`{"choices":[{"delta":{"content":"x"},"finish_reason":null}]}`), false},
		{"openai error", "openai", "text/event-stream", sse(`{"error":{"message":"overloaded"}}`), true},
		{"openai done unterminated", "openai", "text/event-stream", []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]"), true},
		{"openai tail cut mid-event", "openai", "text/event-stream", []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_re"), false},
		{"openai transcription done", "openai", "text/event-stream", sse(`{"type":"transcript.text.delta","delta":"x"}`, `{"type":"transcript.text.done","text":"x"}`), true},
		{"openai transcription cut", "openai", "text/event-stream", sse(`{"type":"transcript.text.delta","delta":"x"}`), false},
		{"openai image generation completed", "openai", "text/event-stream", sse(`{"type":"image_generation.partial_image","b64_json":"QUJD"}`, `{"type":"image_generation.completed","b64_json":"QUJD"}`), true},
		{"openai image edit completed", "openai", "text/event-stream", sse(`{"type":"image_edit.completed","b64_json":"QUJD"}`), true},
		{"openai image cut", "openai", "text/event-stream", sse(`{"type":"image_edit.partial_image","b64_json":"QUJD"}`), false},
		{"ollama done unterminated", "ollama", "application/x-ndjson", []byte("{\"message\":{\"content\":\"x\"},\"done\":false}\n{\"done\":true}"), true},
		{"anthropic stop", "anthropic", "text/event-stream", []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), true},
		{"anthropic cut", "anthropic", "text/event-stream", []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n"), false},
		{"responses completed", "openai_responses", "text/event-stream", sse(`{"type":"response.completed","response":{}}`), true},
		{"responses cut", "openai_responses", "text/event-stream", sse(`{"type":"response.output_text.delta","delta":"x"}`), false},
		{"gemini finish", "google_ai", "text/event-stream", sse(`{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}]}`), true},
		{"gemini finish as a number", "vertex", "application/json", []byte(`[{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":1}]}]`), true},
		{"gemini finish as a number without a name", "vertex", "application/json", []byte(`[{"candidates":[{"finishReason":10}]}]`), true},
		{"gemini unspecified number", "google_ai", "application/json", []byte(`[{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":0}]}]`), false},
		{"gemini unspecified name", "google_ai", "text/event-stream", sse(`{"candidates":[{"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`), false},
		{"gemini cut", "vertex", "application/json", []byte(`[{"candidates":[{"content":{"parts":[{"text":"x"}]}}]}`), false},
		{"ollama done", "ollama", "application/x-ndjson", []byte("{\"message\":{\"content\":\"x\"},\"done\":false}\n{\"done\":true}\n"), true},
		{"ollama cut", "ollama", "application/x-ndjson", []byte("{\"message\":{\"content\":\"x\"},\"done\":false}\n"), false},
		{"no end event in dialect", "huggingface", "text/event-stream", sse(`{"token":{"text":"x"}}`), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, streamEnded(tc.stream, cutStream{upstreamStatus: http.StatusOK, contentType: tc.ct, dialect: tc.dialect}))
		})
	}
	assert.False(t, streamEnded([]byte("not gzip"), cutStream{upstreamStatus: http.StatusOK, contentType: "text/event-stream", contentEncoding: "gzip", dialect: "openai"}),
		"a stream that does not decompress was cut off")
	assert.True(t, streamEnded([]byte(`{"error":{"message":"slow down"}}`), cutStream{upstreamStatus: http.StatusTooManyRequests, contentType: "application/json", dialect: "openai"}),
		"an upstream's error answer is whole as sent")
}

// TAS-93 QA round 2: a native Ollama stream (/api/chat) is charged from the
// prompt_eval_count and eval_count of its done chunk, not estimated.
func TestEndedStream_OllamaNativeUsageIsKept(t *testing.T) {
	t.Parallel()
	native := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte("{\"model\":\"gpt-4o\",\"message\":{\"role\":\"assistant\",\"content\":\"Once upon a time\"},\"done\":false}\n" +
			"{\"model\":\"gpt-4o\",\"message\":{\"role\":\"assistant\",\"content\":\"\"},\"done\":true,\"done_reason\":\"stop\",\"prompt_eval_count\":31,\"eval_count\":17}\n"))
	}
	h := newFailoverHarness(t, native, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.OLLAMA
		primary.Failover = models.LLMFailover{}
	})
	resp, body := h.post("/llm/stream/primary/api/chat", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1)
	assert.Equal(t, 31, recs[0].PromptTokens)
	assert.Equal(t, 17, recs[0].ResponseTokens)
	assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
}

// A stream's usage is read from every event that can be read, whatever else
// the stream holds: a broken event, SSE comments and event names, CRLF line
// ends.
func TestEndedStream_UsageOfReadableEvents(t *testing.T) {
	const (
		chatPath, chatReq = "/v1/chat/completions", `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Tell me a story"}]}`
		msgPath, msgReq   = "/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a story"}]}`
		genPath, genReq   = "/v1beta/models/gpt-4o:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"Tell me a story"}]}]}`

		chatText  = "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time\"}}]}\n\n"
		chatEnd   = "data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":3,\"total_tokens\":14}}\n\ndata: [DONE]\n\n"
		msgText   = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"gpt-4o\",\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Once upon a time\"}}\n\n"
		msgEnd    = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		genText   = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Once upon a time"}]}}],"modelVersion":"gpt-4o"}`
		genEnd    = `{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":3},"modelVersion":"gpt-4o"}`
		broken    = "data: {oops\n\n"
		keepAlive = ": keep-alive\n\n"
	)
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	const sse = "text/event-stream"
	for _, tc := range []struct {
		name                         string
		vendor                       models.Vendor
		path, req, contentType, body string
	}{
		{"openai broken event", models.OPENAI, chatPath, chatReq, sse, chatText + broken + chatEnd},
		{"openai comment", models.OPENAI, chatPath, chatReq, sse, keepAlive + chatText + chatEnd},
		{"openai event name", models.OPENAI, chatPath, chatReq, sse, "event: message\n" + chatText + chatEnd},
		{"openai crlf", models.OPENAI, chatPath, chatReq, sse, crlf(chatText + chatEnd)},
		{"openai field of another type", models.OPENAI, chatPath, chatReq, sse, chatText + strings.Replace(chatEnd, `"choices"`, `"created":"now","choices"`, 1)},
		{"ollama broken event", models.OLLAMA, chatPath, chatReq, sse, chatText + broken + chatEnd},
		{"anthropic broken event", models.ANTHROPIC, msgPath, msgReq, sse, msgText + broken + msgEnd},
		{"anthropic comment", models.ANTHROPIC, msgPath, msgReq, sse, keepAlive + msgText + msgEnd},
		{"anthropic crlf", models.ANTHROPIC, msgPath, msgReq, sse, crlf(msgText + msgEnd)},
		{"google comment", models.GOOGLEAI, genPath + "?alt=sse", genReq, sse, keepAlive + "data: " + genText + "\n\ndata: " + genEnd + "\n\n"},
		{"google broken array element", models.GOOGLEAI, genPath, genReq, "application/json", "[" + genText + ",{oops},\n" + genEnd + "]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, answerWith(http.StatusOK, tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			h.addPrice("gpt-4o", tc.vendor, 0.001)

			resp, body := h.post("/llm/stream/primary"+tc.path, tc.req)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			require.Len(t, recs, 1)
			assert.Equal(t, 11, recs[0].PromptTokens, "the vendor's prompt count")
			assert.Equal(t, 3, recs[0].ResponseTokens, "the vendor's completion count")
			assert.Positive(t, recs[0].Cost)
			assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
		})
	}
}

// When the event that broke is the one with the usage, the call is charged
// from an estimate.
func TestEndedStream_BrokenUsageEventIsEstimated(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, answerWith(http.StatusOK, "text/event-stream",
		"data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"Once upon a time there was a dragon\"}}]}\n\n"+
			"data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tok\n\ndata: [DONE]\n\n"), serveOpenAIText("never"), noFailover)
	h.addPrice("gpt-4o", models.OPENAI, 0.001)

	resp, body := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
}

// A count that could not be read is estimated on its own, next to the one the
// vendor reported; a zero the vendor reported stays.
func TestEndedStream_EachCountIsEstimatedOnItsOwn(t *testing.T) {
	const (
		chatPath = "/v1/chat/completions"
		msgPath  = "/v1/messages"
		text     = "Once upon a time there was a dragon"
		chatText = "data: {\"model\":\"gpt-4o\",\"service_tier\":\"default\",\"choices\":[{\"delta\":{\"content\":\"" + text + "\"}}]}\n\n"
		msgStart = "data: {\"type\":\"message_start\",\"message\":{\"model\":\"gpt-4o\",\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\n"
		msgText  = "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n"
		msgDelta = "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n"
		msgStop  = "data: {\"type\":\"message_stop\"}\n\n"
		estimate = -1
	)
	chatUsage := func(prompt, completion string) string {
		return chatText + "data: {\"model\":\"gpt-4o\",\"choices\":[],\"usage\":{\"prompt_tokens\":" + prompt + ",\"completion_tokens\":" + completion + "}}\n\ndata: [DONE]\n\n"
	}
	wantPrompt := estimateTokens(requestText([]byte(`{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a story"}]}`)))
	wantText := estimateTokens(text)
	require.NotEqual(t, 11, wantPrompt)
	require.NotEqual(t, 3, wantText)
	for _, tc := range []struct {
		name               string
		vendor             models.Vendor
		path, body         string
		prompt, completion int
	}{
		{"anthropic broken message_start", models.ANTHROPIC, msgPath, "data: {\"type\":\"message_start\",oops\n\n" + msgText + msgDelta + msgStop, estimate, 3},
		{"anthropic broken message_delta", models.ANTHROPIC, msgPath, msgStart + msgText + "data: {\"type\":\"message_delta\",oops\n\n" + msgStop, 11, estimate},
		{"anthropic mistyped output_tokens", models.ANTHROPIC, msgPath, msgStart + msgText + strings.Replace(msgDelta, ":3}", `:"3"}`, 1) + msgStop, 11, estimate},
		{"anthropic zero input_tokens", models.ANTHROPIC, msgPath, strings.Replace(msgStart, ":11", ":0", 1) + msgText + msgDelta + msgStop, 0, 3},
		{"anthropic zero output_tokens", models.ANTHROPIC, msgPath, msgStart + msgText + strings.Replace(msgDelta, ":3}", ":0}", 1) + msgStop, 11, 0},
		{"google broken last chunk", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + text + "\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11}}\n\ndata: {\"usageMetadata\":oops\n\n", 11, estimate},
		{"google negative promptTokenCount", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + text + "\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":-11,\"candidatesTokenCount\":3}}\n\n", estimate, 3},
		{"google negative candidatesTokenCount", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + text + "\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":-3}}\n\n", 11, estimate},
		{"openai mistyped prompt_tokens", models.OPENAI, chatPath, chatUsage(`"11"`, "3"), estimate, 3},
		{"openai null completion_tokens", models.OPENAI, chatPath, chatUsage("11", "null"), 11, estimate},
		{"openai negative prompt_tokens", models.OPENAI, chatPath, chatUsage("-11", "3"), estimate, 3},
		{"openai negative completion_tokens", models.OPENAI, chatPath, chatUsage("11", "-3"), 11, estimate},
		{"anthropic negative input_tokens", models.ANTHROPIC, msgPath, strings.Replace(msgStart, ":11", ":-11", 1) + msgText + msgDelta + msgStop, estimate, 3},
		{"anthropic negative output_tokens", models.ANTHROPIC, msgPath, msgStart + msgText + strings.Replace(msgDelta, ":3}", ":-3}", 1) + msgStop, 11, estimate},
		{"openai zero prompt_tokens", models.OPENAI, chatPath, chatUsage("0", "3"), 0, 3},
		{"openai zero completion_tokens", models.OPENAI, chatPath, chatUsage("11", "0"), 11, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, answerWith(http.StatusOK, "text/event-stream", tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			resp, body := h.post("/llm/stream/primary"+tc.path, `{"model":"gpt-4o","stream":true,"max_tokens":500,"messages":[{"role":"user","content":"Tell me a story"}]}`)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			require.Len(t, recs, 1)
			if tc.prompt == estimate {
				tc.prompt = wantPrompt
			}
			if tc.completion == estimate {
				tc.completion = wantText
			}
			assert.Equal(t, tc.prompt, recs[0].PromptTokens, "prompt")
			assert.Equal(t, tc.completion, recs[0].ResponseTokens, "completion")
		})
	}
}

// A stream that can't be decompressed is logged as it arrived. An answer is
// charged from an estimate, an error is not charged.
func TestEndedStream_NotDecompressed(t *testing.T) {
	const sent = "\x28\xb5\x2f\xfd\x00 not text"
	for _, tc := range []struct {
		name     string
		vendor   models.Vendor
		path     string
		status   int
		logged   int // a compressed stream that can't be read has no visible end
		dontLog  bool
		wantBody string
	}{
		{"answer", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent", http.StatusOK, http.StatusBadGateway, false, "not decompressed, base64: KLUv/QAgbm90IHRleHQ="},
		{"error answer", models.OPENAI, "/v1/chat/completions", http.StatusTooManyRequests, http.StatusTooManyRequests, false, "not decompressed, base64: KLUv/QAgbm90IHRleHQ="},
		{"bodies not logged", models.OPENAI, "/v1/chat/completions", http.StatusTooManyRequests, http.StatusTooManyRequests, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Encoding", "zstd")
				answerWith(tc.status, "application/json", sent)(w, r)
			}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
				primary.DontLogBodies = tc.dontLog
			})
			resp, _ := h.post("/llm/stream/primary"+tc.path, `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"Tell me a story"}],"contents":[{"role":"user","parts":[{"text":"Tell me a story"}]}]}`)
			require.Equal(t, tc.status, resp.StatusCode)
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			l := logs[0]
			assert.Equal(t, tc.logged, l.ResponseCode)
			assert.Equal(t, tc.wantBody, l.ResponseBody)
			charged := 0
			for _, rec := range recs {
				charged += rec.TotalTokens
			}
			assert.Equal(t, tc.status == http.StatusOK, charged > 0)
		})
	}
}

// An error answer to a streamed call is logged whatever its format, and never
// charged. One in which nothing can be read has no chat record.
func TestEndedStream_ErrorAnswerIsLogged(t *testing.T) {
	const html, compact, indented = "<html>\nbad gateway</html>", `{"error":{"message":"slow down"}}`, "{\n  \"error\": {\n    \"message\": \"slow down\"\n  }\n}\n"
	for _, tc := range []struct {
		name                    string
		vendor                  models.Vendor
		path, contentType, body string
		status                  int
		records                 int
	}{
		{"openai html", models.OPENAI, "/v1/chat/completions", "text/html", html, http.StatusBadGateway, 0},
		{"openai indented", models.OPENAI, "/v1/chat/completions", "application/json", indented, http.StatusTooManyRequests, 0},
		{"anthropic html", models.ANTHROPIC, "/v1/messages", "text/html", html, http.StatusBadGateway, 0},
		{"responses html", models.OPENAI, "/v1/responses", "text/html", html, http.StatusBadGateway, 0},
		{"openai json", models.OPENAI, "/v1/chat/completions", "application/json", compact, http.StatusTooManyRequests, 1},
		{"anthropic json", models.ANTHROPIC, "/v1/messages", "application/json", compact, http.StatusTooManyRequests, 1},
		{"google html", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent", "text/html", html, http.StatusBadGateway, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, answerWith(tc.status, tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			h.addPrice("gpt-4o", tc.vendor, 0.001)

			resp, _ := h.post("/llm/stream/primary"+tc.path, `{"model":"gpt-4o","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"Hi"}],"contents":[{"role":"user","parts":[{"text":"Hi"}]}]}`)
			require.Equal(t, tc.status, resp.StatusCode)
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			l := logs[0]
			assert.Equal(t, tc.status, l.ResponseCode)
			assert.Equal(t, tc.body, l.ResponseBody)
			assert.Len(t, recs, tc.records)
			for _, rec := range recs {
				assert.Zero(t, rec.TotalTokens)
				assert.Zero(t, rec.Cost)
			}
		})
	}
}

// A streamed call the gateway refuses is logged for a vendor without streams
// too: its parser reads none.
func TestRefusedStream_IsLoggedForAVendorWithoutStreams(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.SYSTEMONE
		primary.Failover = models.LLMFailover{}
	})
	resp, body := h.post("/llm/stream/primary/v1/decisions", `{"model":"gpt-4o","stream":true,"state":{},"questions":{}}`)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
	assert.Equal(t, http.StatusBadRequest, waitForLogs(t, h, 1)[0].ResponseCode)
}

// usage returns every chat record and proxy log of the calls sent so far. The
// two are stored apart, in no fixed order: a stored log does not mean that its
// chat record is stored too.
func (h *failoverHarness) usage() ([]models.LLMChatRecord, []models.ProxyLog) {
	h.t.Helper()
	waitForProxyLogs(h.t, h.proxy, h.db, h.recorder)
	const marker = "test.marker"
	h.recorder.RecordChatRecord(context.Background(), &models.LLMChatRecord{Vendor: marker, TimeStamp: time.Now()})
	awaitStep(h.t, "storing the chat records", func() bool {
		var n int64
		return h.db.Model(&models.LLMChatRecord{}).Where("vendor = ?", marker).Count(&n).Error == nil && n > 0
	})
	var logs []models.ProxyLog
	for _, l := range h.proxyLogs() {
		if l.Vendor != marker {
			logs = append(logs, l)
		}
	}
	return h.chatRecords(), logs
}

// answerWith is a vendor that answers every call the same way.
func answerWith(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// AnalyzeStreamingResponse estimates as the streaming handler does.
func TestAnalyzeStreamingResponse_NotDecompressedIsEstimated(t *testing.T) {
	t.Parallel()
	db, recorder := setupParallelTest(t)
	r := httptest.NewRequest(http.MethodPost, "/llm/stream/primary/v1/chat/completions", nil)
	r = r.WithContext(analytics.WithHandler(r.Context(), recorder))
	AnalyzeStreamingResponse(services.NewService(db), &models.LLM{ID: 7, Name: "x", Vendor: models.OPENAI}, &models.App{ID: 3}, http.StatusOK, []byte("\x28\xb5\x2f\xfd\x00"),
		[]byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"Tell me a story"}]}`), r, nil, time.Now(), "zstd")
	waitForAnalytics(t, db, 1)
	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	assert.Positive(t, rec.PromptTokens)
}
