package proxy

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/responses"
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
	got, est := withEstimatedUsage(nil, req, "Once upon a time")
	require.True(t, est)
	assert.Positive(t, got.GetPromptTokens())
	assert.Positive(t, got.GetResponseTokens())

	// The vendor's prompt count (Anthropic's message_start) is kept.
	got, est = withEstimatedUsage(&responses.GenericResponse{Model: "m", PromptTokens: 42, Choices: 1}, req, "Once")
	require.True(t, est)
	assert.Equal(t, 42, got.GetPromptTokens())
	assert.Positive(t, got.GetResponseTokens())
	assert.Equal(t, "m", got.GetModel())

	// Reasoning tokens the vendor reported are kept with its completion
	// count, and dropped with an estimated one.
	seven := 7
	got, est = withEstimatedUsage(&responses.GenericResponse{CompletionTokens: 9, ReasoningTokens: &seven}, req, "")
	require.True(t, est)
	assert.Equal(t, &seven, models.ReasoningTokens(got))
	got, _ = withEstimatedUsage(&responses.GenericResponse{ReasoningTokens: &seven}, req, "Once")
	assert.Nil(t, models.ReasoningTokens(got))

	// Full usage: unchanged.
	full := &responses.GenericResponse{PromptTokens: 5, CompletionTokens: 7}
	got, est = withEstimatedUsage(full, req, "text")
	assert.False(t, est)
	assert.Same(t, full, got)

	// Nothing generated yet: only the prompt.
	got, est = withEstimatedUsage(nil, req, "")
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

			waitForAnalytics(t, h.db, 1)
			h.proxy.waitForAnalyzers()
			recs := h.chatRecords()
			require.Len(t, recs, 1)
			assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
			assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
			assert.Positive(t, recs[0].Cost)
			logs := waitForLogs(t, h, 1)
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

	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
	logs := waitForLogs(t, h, 1)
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

	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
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
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Equal(t, 11, recs[0].PromptTokens)
	assert.Equal(t, 3, recs[0].ResponseTokens)
	logs := waitForLogs(t, h, 1)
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
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Equal(t, 31, recs[0].PromptTokens)
	assert.Equal(t, 17, recs[0].ResponseTokens)
	logs := waitForLogs(t, h, 1)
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
			waitForAnalytics(t, h.db, 1)
			h.proxy.waitForAnalyzers()
			recs := h.chatRecords()
			require.Len(t, recs, 1)
			assert.Equal(t, 11, recs[0].PromptTokens, "the vendor's prompt count")
			assert.Equal(t, 3, recs[0].ResponseTokens, "the vendor's completion count")
			assert.Positive(t, recs[0].Cost)
			assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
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
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens, "prompt estimated from the request")
	assert.Positive(t, recs[0].ResponseTokens, "completion estimated from the text streamed")
	assert.Positive(t, recs[0].Cost)
}

// An error answer to a streamed call is recorded at zero, whatever its format.
func TestEndedStream_ErrorAnswerIsLogged(t *testing.T) {
	const html, indented = "<html>\nbad gateway</html>", "{\n  \"error\": {\n    \"message\": \"slow down\"\n  }\n}\n"
	for _, tc := range []struct {
		name                    string
		vendor                  models.Vendor
		path, contentType, body string
		status                  int
	}{
		{"openai html", models.OPENAI, "/v1/chat/completions", "text/html", html, http.StatusBadGateway},
		{"openai indented", models.OPENAI, "/v1/chat/completions", "application/json", indented, http.StatusTooManyRequests},
		{"anthropic html", models.ANTHROPIC, "/v1/messages", "text/html", html, http.StatusBadGateway},
		{"google html", models.GOOGLEAI, "/v1beta/models/gpt-4o:streamGenerateContent", "text/html", html, http.StatusBadGateway},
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
			waitForAnalytics(t, h.db, 1)
			h.proxy.waitForAnalyzers()
			recs := h.chatRecords()
			require.Len(t, recs, 1)
			assert.Zero(t, recs[0].TotalTokens)
			assert.Zero(t, recs[0].Cost)
			assert.Equal(t, tc.status, waitForLogs(t, h, 1)[0].ResponseCode)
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

// answerWith is a vendor that answers every call the same way.
func answerWith(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}
