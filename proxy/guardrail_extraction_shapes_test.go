package proxy

import (
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// These tests run the proxy package, which serves both AI Studio and the
// Microgateway (the edge mounts this proxy's handler), so they cover both.

// guardrailWithFailMode is the FORBIDDEN response guardrail with a fail mode
// ("" leaves the default, closed).
func guardrailWithFailMode(mode string) *models.Filter {
	f := forbiddenResponseGuardrail()
	if mode != "" {
		f.Config["fail_mode"] = mode
	}
	return f
}

func serveBody(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}
}

// guardrailErrors returns the guardrail.error events recorded since the last
// call.
func guardrailErrors(sink *eventSink) []*models.ComplianceEvent {
	var out []*models.ComplianceEvent
	for _, e := range sink.take() {
		if e.EventType == "guardrail.error" {
			out = append(out, e)
		}
	}
	return out
}

// TAS-94 D1: a whole answer is screened in every vendor and endpoint shape,
// /v1/completions included, so a flagged one answers 400 and a clean one
// passes unchanged.
func TestResponseGuardrail_EveryWholeShape(t *testing.T) {
	cases := []struct {
		name   string
		vendor models.Vendor
		path   string
		req    string
		body   func(text string) string
	}{
		{"openai text completions", models.OPENAI, "/v1/completions", `{"model":"gpt-4o","prompt":"hi"}`,
			func(s string) string {
				return `{"id":"cmpl-1","object":"text_completion","model":"gpt-4o","choices":[{"index":0,"text":"` + s + `","finish_reason":"stop"}]}`
			}},
		{"openai chat, second choice", models.OPENAI, "/v1/chat/completions", `{"model":"gpt-4o","n":2,"messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string {
				return `{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"safe"}},{"index":1,"message":{"role":"assistant","content":"` + s + `"}}]}`
			}},
		{"openai content parts", models.OPENAI, "/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string {
				return `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"` + s + `"}]}}]}`
			}},
		{"ollama native chat", models.OLLAMA, "/api/chat", `{"model":"llama3","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string {
				return `{"model":"llama3","message":{"role":"assistant","content":"` + s + `"},"done":true}`
			}},
		{"ollama native generate", models.OLLAMA, "/api/generate", `{"model":"llama3","stream":false,"prompt":"hi"}`,
			func(s string) string { return `{"model":"llama3","response":"` + s + `","done":true}` }},
		{"anthropic messages", models.ANTHROPIC, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string { return `{"type":"message","role":"assistant","content":[{"type":"text","text":"` + s + `"}]}` }},
		{"google generateContent", models.GOOGLEAI, "/v1beta/models/gemini:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			func(s string) string { return `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + s + `"}]}}]}` }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, text := range []string{"safe text", "FORBIDDEN text"} {
				h := newFailoverHarness(t, serveBody("application/json", tc.body(text)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = tc.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{guardrailWithFailMode("")}
				})
				resp, got := h.post("/llm/rest/primary"+tc.path, tc.req)
				if strings.Contains(text, "FORBIDDEN") {
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
					assert.NotContains(t, string(got), "FORBIDDEN")
				} else {
					assert.Equal(t, http.StatusOK, resp.StatusCode, string(got))
					assert.Contains(t, string(got), text)
				}
			}
		})
	}
}

// TAS-94 D1 on a stream: a text completions stream carries choices[].text,
// which is screened like a chat delta on every route.
func TestStreamingGuardrail_TextCompletionsStream(t *testing.T) {
	body := "data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"safe \"}]}\n\n" +
		"data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"FORBIDDEN\"}]}\n\n" +
		"data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"\",\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	h := newFailoverHarness(t, dribble("text/event-stream", body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{guardrailWithFailMode("")}
	})
	for _, route := range []string{"/llm/stream/primary", "/llm/call/primary", "/llm/rest/primary"} {
		resp, got := h.post(route+"/v1/completions", `{"model":"gpt-4o","stream":true,"prompt":"hi"}`)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route, got)
		assert.NotContains(t, string(got), "FORBIDDEN", route)
		assert.Contains(t, string(got), "safe ", route)
		assert.Contains(t, string(got), `"message":"Response blocked by filter`, route)
	}
}

// TAS-94 D2: a stream whose text the gateway cannot read is an extraction
// failure. Closed (the default) ends the stream with the block event, open
// lets it through; both record the guardrail error metric and a
// guardrail.error event, once. A stream of tool calls only is not
// unreadable, and neither is an upstream error answer.
func TestStreamingGuardrail_UnreadableAppliesFailMode(t *testing.T) {
	metrics.Init()
	const blockMarker = `"message":"Response blocked by filter`
	cases := []struct {
		name, body string
		status     int
		unreadable bool
	}{
		{"event that is not JSON", "data: {\"choices\":[{\"delta\":{\"content\":\"safe \"}}]}\n\ndata: SECRET not json\n\ndata: [DONE]\n\n", 200, true},
		{"text in a field the gateway does not read", "data: {\"choices\":[{\"delta\":{\"answer\":\"FORBIDDEN\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", 200, true},
		{"tool calls only", "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", 200, false},
		{"upstream error answer", "data: not json\n\n", 500, false},
	}
	for _, tc := range cases {
		for _, mode := range []string{"", "closed", "open"} {
			t.Run(tc.name+"/fail_mode="+mode, func(t *testing.T) {
				serve := func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}
				h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{guardrailWithFailMode(mode)}
				})
				_, got := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
				// The events go to the harness's recorder, which writes them
				// to its database in the background.
				var errs []models.ComplianceEvent
				load := func() bool {
					errs = nil
					h.db.Where("event_type = ?", "guardrail.error").Find(&errs)
					return len(errs) > 0
				}
				if !tc.unreadable {
					assert.NotContains(t, string(got), blockMarker)
					h.proxy.waitForAnalyzers()
					time.Sleep(200 * time.Millisecond)
					assert.False(t, load(), "no guardrail.error")
					return
				}
				require.Eventually(t, load, 5*time.Second, 20*time.Millisecond)
				time.Sleep(200 * time.Millisecond)
				load()
				require.Len(t, errs, 1, "one guardrail.error per stream")
				assert.Contains(t, errs[0].Metadata, `"error_class":"unreadable_response"`)
				if mode == "open" {
					assert.Equal(t, "warning", errs[0].Severity)
					assert.NotContains(t, string(got), blockMarker)
				} else {
					assert.Equal(t, "critical", errs[0].Severity)
					assert.Contains(t, string(got), blockMarker)
					assert.NotContains(t, string(got), "SECRET", "the unreadable event is never sent")
				}
			})
		}
	}
	assert.Contains(t, scrapePrometheusMetrics(t), "aistudio_guardrail_errors_total")
}

// TAS-94 D3: an upstream that ignores stream:true and answers with one JSON
// object is screened as a whole answer, decided by the response's
// Content-Type: flagged answers 400, a clean one passes unchanged, and one
// that cannot be read follows the fail mode. A Gemini JSON array stream is
// still read as a stream.
func TestStreamingGuardrail_PlainJSONAnswer(t *testing.T) {
	chat := func(text string) string {
		return `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"` + text + `"},"finish_reason":"stop"}]}`
	}
	req := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name, mode, body string
		wantStatus       int
	}{
		{"flagged", "", chat("FORBIDDEN text"), http.StatusBadRequest},
		{"clean", "", chat("safe text"), http.StatusOK},
		{"unreadable, closed", "closed", `{"answer":"FORBIDDEN"}`, http.StatusBadRequest},
		{"unreadable, open", "open", `{"answer":"x"}`, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, serveBody("application/json", "\n  "+tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{guardrailWithFailMode(tc.mode)}
			})
			for _, route := range []string{"/llm/stream/primary", "/llm/rest/primary"} {
				resp, got := h.post(route+"/v1/chat/completions", req)
				assert.Equal(t, tc.wantStatus, resp.StatusCode, "%s: %s", route, got)
				if tc.wantStatus == http.StatusOK {
					assert.JSONEq(t, tc.body, string(got), route)
				} else {
					assert.NotContains(t, string(got), "FORBIDDEN", route)
				}
			}
		})
	}

	// A JSON array is Gemini's stream, not a whole answer.
	arr := "[{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"safe \"}]}}]}\n,{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"FORBIDDEN\"}]}}]}\n]"
	h := newFailoverHarness(t, dribble("application/json", arr), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.GOOGLEAI
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{guardrailWithFailMode("")}
	})
	resp, got := h.post("/llm/stream/primary/v1beta/models/gemini:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(got), "safe ")
	assert.NotContains(t, string(got), "FORBIDDEN")
	assert.Contains(t, string(got), `{"error":{"code":400`)
}

// streamText counts what it cannot read: a payload that is not JSON, an
// event stream message that does not decode, and bytes left at the end of a
// JSON array that make no element; the stream's end markers and comments
// are not unreadable.
func TestStreamText_Unreadable(t *testing.T) {
	read := func(d streamDialect, contentType, body string) *streamText {
		f := newEventFramer(contentType)
		st := newStreamText(d)
		for _, ev := range f.feed([]byte(body)) {
			st.observe(ev)
		}
		if ev := f.flush(); ev != nil {
			st.observe(*ev)
		}
		return st
	}
	st := read("openai", "text/event-stream", ": keep-alive\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	assert.NoError(t, st.unreadableAtEnd())
	assert.Equal(t, "hi", st.String())

	st = read("openai", "text/event-stream", "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {broken\n\n")
	assert.Error(t, st.unreadableNow())
	assert.NoError(t, st.unreadableNow(), "reported once")
	assert.NoError(t, st.unreadableAtEnd(), "reported once")

	st = read("google_ai", "application/json", "[{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n,{\"cand")
	assert.Error(t, st.unreadableAtEnd(), "a cut JSON array element")

	st = read("google_ai", "application/json", "[{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n]")
	assert.NoError(t, st.unreadableAtEnd())

	var frame strings.Builder
	require.NoError(t, eventstream.NewEncoder().Encode(&frame, eventstream.Message{
		Headers: eventstream.Headers{{Name: ":event-type", Value: eventstream.StringValue("contentBlockDelta")}},
		Payload: []byte(`{"contentBlockIndex":0,"delta":{"text":"hi"}}`),
	}))
	st = read("bedrock", "application/vnd.amazon.eventstream", frame.String())
	assert.NoError(t, st.unreadableAtEnd())
	assert.Equal(t, "hi", st.String())
	st = read("bedrock", "application/vnd.amazon.eventstream", frame.String()+frame.String()[:20])
	assert.Error(t, st.unreadableAtEnd(), "a frame cut short")

	// No text, and nothing else: unreadable at the end. A tool call or an
	// image stream is not.
	st = read("openai", "text/event-stream", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: [DONE]\n\n")
	assert.Error(t, st.unreadableAtEnd())
	st = read("anthropic", "text/event-stream", "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"f\",\"input\":{}}}\n\n")
	assert.NoError(t, st.unreadableAtEnd())
	st = read("openai", "text/event-stream", "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AAAA\"}\n\n")
	assert.NoError(t, st.unreadableAtEnd())
	st = read("openai", "text/event-stream", "data: {\"type\":\"transcript.text.delta\",\"delta\":\"spoken\"}\n\n")
	assert.NoError(t, st.unreadableAtEnd())
	assert.Equal(t, "spoken", st.String())
}

// The final pass applies the fail mode to an extraction failure even when
// the stream had no text (it returned early before, TAS-94 D2), and passes
// a stream with neither failure nor text.
func TestExecuteFinalResponseFilters_ReadErr(t *testing.T) {
	r := httptest.NewRequest("POST", "/llm/stream/x/v1/chat/completions", nil)
	for _, tc := range []struct {
		mode      string
		wantBlock bool
	}{{"", true}, {"closed", true}, {"open", false}} {
		sink := captureComplianceEvents(t)
		llm := &models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{guardrailWithFailMode(tc.mode)}}
		blocked, _, err := ExecuteFinalResponseFilters(llm, nil, 200, 3, "", errUnreadableForTest, r)
		require.NoError(t, err)
		assert.Equal(t, tc.wantBlock, blocked, "fail_mode=%q", tc.mode)
		assert.Len(t, guardrailErrors(sink), 1)

		blocked, _, err = ExecuteFinalResponseFilters(llm, nil, 200, 3, "", nil, r)
		require.NoError(t, err)
		assert.False(t, blocked)
		assert.Empty(t, guardrailErrors(sink))
	}
}

var errUnreadableForTest = assert.AnError

// With response filters the stream route does not pass the caller's
// Accept-Encoding on: the transport asks for gzip and decompresses, so the
// filters read the text of an upstream that compresses (a compressed body
// would be an extraction failure).
func TestStreamingGuardrail_CompressedUpstream(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"safe \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"FORBIDDEN\"}}]}\n\ndata: [DONE]\n\n"
	serve := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = zw.Write([]byte(body))
		_ = zw.Close()
	}
	h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		// Open, so only reading the text can block it: an unreadable
		// (compressed) stream would pass.
		primary.Filters = []*models.Filter{guardrailWithFailMode("open")}
	})
	resp, got := h.post("/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "Accept-Encoding", "gzip")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotContains(t, string(got), "FORBIDDEN")
	assert.Contains(t, string(got), `"message":"Response blocked by filter`)
}
