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
			func(s string) string {
				return `{"type":"message","role":"assistant","content":[{"type":"text","text":"` + s + `"}]}`
			}},
		{"anthropic thinking with a tool call", models.ANTHROPIC, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string {
				return `{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"` + s + `","signature":"sig"},{"type":"tool_use","id":"t1","name":"f","input":{}}]}`
			}},
		{"deepseek reasoning_content", models.OPENAI, "/v1/chat/completions", `{"model":"deepseek-reasoner","messages":[{"role":"user","content":"hi"}]}`,
			func(s string) string {
				return `{"choices":[{"message":{"role":"assistant","reasoning_content":"` + s + `","content":"ok"}}]}`
			}},
		{"google generateContent", models.GOOGLEAI, "/v1beta/models/gemini:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			func(s string) string {
				return `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + s + `"}]}}]}`
			}},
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
	clean := "data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"safe \"}]}\n\n"
	rest := "data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"FORBIDDEN\"}]}\n\n" +
		"data: {\"object\":\"text_completion\",\"choices\":[{\"index\":0,\"text\":\"\",\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	var h *failoverHarness
	var route string
	h = newFailoverHarness(t, cleanFirst(t, &h, &route, "text/event-stream", clean, rest), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{guardrailWithFailMode("")}
	})
	for _, route = range []string{"/llm/stream/primary", "/llm/call/primary", "/llm/rest/primary"} {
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
				assert.NotZero(t, errs[0].AppID)
				assert.Contains(t, errs[0].Metadata, `"request_id":"`)
				if mode == "open" {
					assert.Equal(t, "warning", errs[0].Severity)
					assert.NotContains(t, string(got), blockMarker)
					// Open: events held while the stream showed no text go
					// out once it has ended.
					assert.Contains(t, string(got), "data: [DONE]", "the held events are delivered")
				} else {
					assert.Equal(t, "critical", errs[0].Severity)
					assert.Contains(t, string(got), blockMarker)
					assert.NotContains(t, string(got), "SECRET", "the unreadable event is never sent")
					// Text the gateway cannot read never reaches the client
					// before the decision (vhgj.230): the stream's events are
					// held until it shows text.
					assert.NotContains(t, string(got), "FORBIDDEN", "the unread text is never sent")
				}
			})
		}
	}
	assert.Contains(t, scrapePrometheusMetrics(t), "aistudio_guardrail_errors_total")
}

// refusalReasons are the reasons a block of each refusal case names.
var refusalReasons = map[string]string{
	"openai content_filter": "finish_reason: content_filter",
	"gemini SAFETY":         "finishReason: SAFETY",
	"anthropic refusal":     "stop_reason: refusal",
}

// vhgj.235: a whole answer that shows no text field, tool call or image is
// an extraction failure, as a stream of the same shape is (D2): closed (the
// default) blocks it, open lets it through, and both record one
// guardrail.error event and the metric. Known text-free answers (tool
// calls, embeddings) pass with no event; an empty answer and a vendor's
// refusal do not (vhgj.237, 8ytn).
func TestResponseGuardrail_WholeBodyWithNoTextAppliesFailMode(t *testing.T) {
	metrics.Init()
	chatReq := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name       string
		vendor     models.Vendor
		path, req  string
		body       string
		unreadable bool
	}{
		{"openai message with an unknown field only", models.OPENAI, "/v1/chat/completions", chatReq,
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","answer":"FORBIDDEN"},"finish_reason":"stop"}]}`, true},
		{"anthropic block of an unknown type", models.ANTHROPIC, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			`{"type":"message","role":"assistant","content":[{"type":"text_v9","body":"FORBIDDEN"}]}`, true},
		// vhgj.237: an empty text field is no text.
		{"openai empty content and an unknown field", models.OPENAI, "/v1/chat/completions", chatReq,
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"","answer":"FORBIDDEN"},"finish_reason":"stop"}]}`, true},
		{"anthropic empty text and an unknown block", models.ANTHROPIC, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			`{"type":"message","role":"assistant","content":[{"type":"text","text":""},{"type":"text_v9","body":"FORBIDDEN"}]}`, true},
		{"openai empty answer, no refusal", models.OPENAI, "/v1/chat/completions", chatReq,
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`, true},
		// 8ytn: a vendor refusal with no text is blocked like any other,
		// and the block names the vendor's reason (refusalReasons).
		{"openai content_filter", models.OPENAI, "/v1/chat/completions", chatReq,
			`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":null},"logprobs":null,"finish_reason":"content_filter"}],"usage":{"prompt_tokens":5,"completion_tokens":0,"total_tokens":5}}`, true},
		{"gemini SAFETY", models.GOOGLEAI, "/v1beta/models/gemini:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			`{"candidates":[{"finishReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_DANGEROUS_CONTENT","probability":"HIGH"}]}]}`, true},
		{"anthropic refusal", models.ANTHROPIC, "/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			`{"type":"message","role":"assistant","content":[],"stop_reason":"refusal"}`, true},
		{"openai tool calls only", models.OPENAI, "/v1/chat/completions", chatReq,
			`{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, false},
		{"embeddings", models.OPENAI, "/v1/embeddings", `{"model":"text-embedding-3-small","input":"hi"}`,
			`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small"}`, false},
	}
	for _, tc := range cases {
		for _, mode := range []string{"", "closed", "open"} {
			t.Run(tc.name+"/fail_mode="+mode, func(t *testing.T) {
				h := newFailoverHarness(t, serveBody("application/json", tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = tc.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{guardrailWithFailMode(mode)}
				})
				resp, got := h.post("/llm/rest/primary"+tc.path, tc.req)
				var errs []models.ComplianceEvent
				load := func() bool {
					errs = nil
					h.db.Where("event_type = ?", "guardrail.error").Find(&errs)
					return len(errs) > 0
				}
				if !tc.unreadable || mode == "open" {
					assert.Equal(t, http.StatusOK, resp.StatusCode, string(got))
					assert.JSONEq(t, tc.body, string(got))
				} else {
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
					assert.NotContains(t, string(got), "FORBIDDEN")
					assert.Contains(t, string(got), "upstream returned no readable content")
					if reason, ok := refusalReasons[tc.name]; ok {
						assert.Contains(t, string(got), "upstream returned no readable content ("+reason+")", "the block names the vendor's reason")
					}
				}
				if !tc.unreadable {
					// The handler starts its analysis after the answer is
					// sent; wait for its proxy log rather than for the
					// analyzers, whose Add could race the Wait.
					require.Eventually(t, func() bool { return len(h.proxyLogs()) > 0 }, 5*time.Second, 20*time.Millisecond)
					time.Sleep(200 * time.Millisecond)
					assert.False(t, load(), "no guardrail.error")
					return
				}
				require.Eventually(t, load, 5*time.Second, 20*time.Millisecond)
				time.Sleep(200 * time.Millisecond)
				load()
				require.Len(t, errs, 1, "one guardrail.error")
				assert.Contains(t, errs[0].Metadata, `"error_class":"unreadable_response"`)
				assert.NotZero(t, errs[0].AppID)
				assert.Contains(t, errs[0].Metadata, `"request_id":"`)
				if mode == "open" {
					assert.Equal(t, "warning", errs[0].Severity)
				} else {
					assert.Equal(t, "critical", errs[0].Severity)
				}
			})
		}
	}
	assert.Contains(t, scrapePrometheusMetrics(t), "aistudio_guardrail_errors_total")
}

// 8ytn: a stream that ends with no text and the vendor's refusal or
// filter signal is an extraction failure like any other: closed blocks it
// and the block names the vendor's reason; open relays it as the vendor
// sent it. An empty stream with no such signal is blocked with no reason.
func TestStreamingGuardrail_VendorRefusal(t *testing.T) {
	sse := "text/event-stream"
	chatReq := `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name, path, req string
		vendor          models.Vendor
		body, reason    string
	}{
		{"openai content_filter", "/v1/chat/completions", chatReq, models.OPENAI,
			"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n",
			" (finish_reason: content_filter)"},
		{"gemini SAFETY", "/v1beta/models/m:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, models.GOOGLEAI,
			"data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n", " (finishReason: SAFETY)"},
		{"anthropic refusal", "/v1/messages", `{"model":"m","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, models.ANTHROPIC,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"refusal\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", " (stop_reason: refusal)"},
		// vhgj.238 probes: data the gateway does not read before a refusal.
		{"anthropic unknown event before a refusal", "/v1/messages", `{"model":"m","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, models.ANTHROPIC,
			"event: output_delta\ndata: {\"type\":\"output_delta\",\"delta\":{\"text\":\"FORBIDDEN\"}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"refusal\"}}\n\n", " (stop_reason: refusal)"},
		{"openai choice-level field before content_filter", "/v1/chat/completions", chatReq, models.OPENAI,
			"data: {\"choices\":[{\"delta\":{},\"answer\":\"FORBIDDEN\"}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n", " (finish_reason: content_filter)"},
		{"gemini candidate-level field before SAFETY", "/v1beta/models/m:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, models.GOOGLEAI,
			"data: {\"candidates\":[{\"output\":\"FORBIDDEN\"}]}\n\ndata: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n", " (finishReason: SAFETY)"},
		{"openai empty answer, no refusal", "/v1/chat/completions", chatReq, models.OPENAI,
			"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\ndata: {\"choices\":[{\"delta\":{}}]}\n\ndata: [DONE]\n\n", ""},
	}
	for _, tc := range cases {
		for _, mode := range []string{"closed", "open"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				h := newFailoverHarness(t, dribble(sse, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = tc.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{guardrailWithFailMode(mode)}
				})
				resp, got := h.post("/llm/stream/primary"+tc.path, tc.req)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
				if mode == "open" {
					assert.Equal(t, tc.body, string(got), "open relays the stream as the vendor sent it")
					return
				}
				assert.Contains(t, string(got), "blocked by filter")
				assert.Contains(t, string(got), "upstream returned no readable content"+tc.reason)
				assert.NotContains(t, string(got), "FORBIDDEN")
			})
		}
	}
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
	clean := "[{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"safe \"}]}}]}\n"
	rest := ",{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"FORBIDDEN\"}]}}]}\n]"
	var h *failoverHarness
	route := "/llm/stream/primary"
	h = newFailoverHarness(t, cleanFirst(t, &h, &route, "application/json", clean, rest), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.GOOGLEAI
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{guardrailWithFailMode("")}
	})
	resp, got := h.post(route+"/v1beta/models/gemini:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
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

// TAS-94 vhgj.230/D3: a JSON answer to a streaming request is screened whole
// whatever its Content-Type, unless that is a stream's: labelled
// text/plain, octet-stream or nothing it answers 400 when flagged, and none
// of it reaches the client. Under an NDJSON Content-Type it is read as a
// stream: its message is read, so a flagged one is blocked in either fail
// mode, and one the gateway cannot read is held, then blocked under closed.
func TestStreamingGuardrail_PlainJSONAnyContentType(t *testing.T) {
	const flagged = `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"FORBIDDEN text"},"finish_reason":"stop"}]}` + "\n"
	req := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	serve := func(contentType *string, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if contentType == nil {
				w.Header()["Content-Type"] = nil // no Content-Type, and no sniffing
			} else {
				w.Header().Set("Content-Type", *contentType)
			}
			_, _ = w.Write([]byte(body))
		}
	}
	ct := func(s string) *string { return &s }
	for _, tc := range []struct {
		name        string
		contentType *string
	}{{"text/plain", ct("text/plain; charset=utf-8")}, {"octet-stream", ct("application/octet-stream")}, {"none", nil}} {
		for _, mode := range []string{"", "open"} {
			t.Run(tc.name+"/fail_mode="+mode, func(t *testing.T) {
				h := newFailoverHarness(t, serve(tc.contentType, flagged), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{guardrailWithFailMode(mode)}
				})
				resp, got := h.post("/llm/stream/primary/v1/chat/completions", req)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
				assert.NotContains(t, string(got), "FORBIDDEN")
			})
		}
	}

	ndjson := ct("application/x-ndjson")
	for _, mode := range []string{"", "closed", "open"} {
		t.Run("x-ndjson flagged/fail_mode="+mode, func(t *testing.T) {
			h := newFailoverHarness(t, serve(ndjson, flagged), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{guardrailWithFailMode(mode)}
			})
			_, got := h.post("/llm/stream/primary/v1/chat/completions", req)
			assert.NotContains(t, string(got), "FORBIDDEN")
			assert.Contains(t, string(got), "Response blocked by filter")
		})
	}
	t.Run("x-ndjson unreadable/fail_mode=closed", func(t *testing.T) {
		h := newFailoverHarness(t, serve(ndjson, `{"answer":"FORBIDDEN"}`+"\n"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{guardrailWithFailMode("closed")}
		})
		_, got := h.post("/llm/stream/primary/v1/chat/completions", req)
		assert.NotContains(t, string(got), "FORBIDDEN")
		assert.Contains(t, string(got), "Response blocked by filter")
	})
}

// TAS-94 vhgj.231: model reasoning reaches the client like the answer, so a
// stream's reasoning is screened like its text, in every vendor's shape,
// and a stream of reasoning only is not text-free. The flagged reasoning
// never reaches the client.
func TestStreamingGuardrail_Reasoning(t *testing.T) {
	sse := "text/event-stream"
	chatReq := `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name, contentType, path, req string
		vendor                       models.Vendor
		body                         string
	}{
		{"anthropic thinking_delta", sse, "/v1/messages", `{"model":"m","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, models.ANTHROPIC,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"FORBIDDEN\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		{"openai-compatible reasoning_content", sse, "/v1/chat/completions", chatReq, models.OPENAI,
			"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"reasoning_content\":\"FORBIDDEN\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
		{"openai-compatible reasoning", sse, "/v1/chat/completions", chatReq, models.OLLAMA,
			"data: {\"choices\":[{\"delta\":{\"reasoning\":\"FORBIDDEN\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
		{"ollama native thinking", "application/x-ndjson", "/api/chat", chatReq, models.OLLAMA,
			"{\"message\":{\"role\":\"assistant\",\"thinking\":\"FORBIDDEN\",\"content\":\"\"},\"done\":false}\n{\"done\":true}\n"},
		{"ollama native generate thinking", "application/x-ndjson", "/api/generate", `{"model":"m","stream":true,"prompt":"hi"}`, models.OLLAMA,
			"{\"thinking\":\"FORBIDDEN\",\"response\":\"\",\"done\":false}\n{\"done\":true}\n"},
		{"responses reasoning summary", sse, "/v1/responses", `{"model":"m","stream":true,"input":"hi"}`, models.OPENAI,
			"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"FORBIDDEN\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n"},
		{"gemini thought", sse, "/v1beta/models/m:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, models.GOOGLEAI,
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"FORBIDDEN\",\"thought\":true}]}}]}\n\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, dribble(tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
				// Open: only reading the reasoning can block it (a stream
				// with no text would pass).
				primary.Filters = []*models.Filter{guardrailWithFailMode("open")}
			})
			resp, got := h.post("/llm/stream/primary"+tc.path, tc.req)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
			assert.NotContains(t, string(got), "FORBIDDEN")
			assert.Contains(t, string(got), "blocked by filter")
		})
	}

	t.Run("bedrock reasoningContent", func(t *testing.T) {
		var s []byte
		s = append(s, bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})...)
		s = append(s, bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"reasoningContent": map[string]any{"text": "FORBIDDEN"}}})...)
		s = append(s, bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})...)
		s = append(s, bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})...)
		s = append(s, bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 1, "outputTokens": 1, "totalTokens": 2}})...)
		h := bedrockHarness(t, &bedrockRecorder{reply: s}, guardrailWithFailMode("open"))
		resp, got := h.postBedrock("/llm/stream/primary/model/anthropic.claude-3/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
		assert.NotContains(t, string(got), "FORBIDDEN")
		assert.Contains(t, string(got), "blocked by filter")
	})
}

// vhgj.230 on the native Bedrock stream: under fail_mode closed, a Converse
// stream whose text is in a field the gateway does not read is held, then
// blocked at its end: none of it reaches the client.
func TestBedrockStream_UnreadTextHeldUnderClosed(t *testing.T) {
	var s []byte
	s = append(s, bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})...)
	s = append(s, bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"citation": map[string]any{"text": "FORBIDDEN"}}})...)
	s = append(s, bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})...)
	s = append(s, bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})...)
	s = append(s, bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 1, "outputTokens": 1, "totalTokens": 2}})...)
	for _, mode := range []string{"closed", "open"} {
		h := bedrockHarness(t, &bedrockRecorder{reply: s}, guardrailWithFailMode(mode))
		resp, got := h.postBedrock("/llm/stream/primary/model/anthropic.claude-3/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
		if mode == "closed" {
			assert.NotContains(t, string(got), "FORBIDDEN")
			assert.NotContains(t, string(got), "messageStart", "nothing is released before the decision")
			assert.Contains(t, string(got), "validationException")
		} else {
			// Open: the stream passes once it has ended.
			assert.Contains(t, string(got), "FORBIDDEN")
			assert.NotContains(t, string(got), "validationException")
		}
	}
}
