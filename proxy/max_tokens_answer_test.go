package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// An answer cut short at max tokens says "length" on /ai/ and /v1, streamed
// and buffered, whichever vendor served it. Vertex, which has its own enum
// numbers, is in TestGeminiStoppedAnswer_FinishReason.
func TestMaxTokensAnswer_SaysLength(t *testing.T) {
	t.Parallel()
	anthropic := func(reason string) string {
		return "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + reason + "\"},\"usage\":{\"output_tokens\":3}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	ends := map[string]string{ // what follows the text "hello"
		"openai":    `data: {"id":"c","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n",
		"anthropic": anthropic("max_tokens"),
		"google":    `{"candidates":[{"finishReason":2}]}]`,
		"ollama":    `{"model":"gpt-4o","message":{"role":"assistant","content":""},"done":true,"done_reason":"length"}` + "\n",
		"bedrock":   bedrockStreamEnd(t, "max_tokens"),
	}
	vendors := cutOffVendors(t)
	require.Len(t, vendors, len(ends))
	for _, v := range vendors {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			assertFinishReason(t, v, ends[v.name], bedrockAnswer("max_tokens"), "length")
		})
	}

	// So does one that filled the model's context window. A refusal is not cut
	// short, but no normal end either.
	for _, tc := range []struct{ vendor, sent, want string }{
		{"anthropic", "model_context_window_exceeded", "length"},
		{"bedrock", "model_context_window_exceeded", "length"},
		{"anthropic", "refusal", "content_filter"},
	} {
		for _, v := range vendors {
			if v.name != tc.vendor {
				continue
			}
			end := anthropic(tc.sent)
			if v.vendor == models.BEDROCK {
				end = bedrockStreamEnd(t, tc.sent)
			}
			t.Run(tc.vendor+" "+tc.sent, func(t *testing.T) {
				t.Parallel()
				assertFinishReason(t, v, end, bedrockAnswer(tc.sent), tc.want)
			})
		}
	}
}

// A Bedrock answer that was cut short or filtered does not end as a normal
// turn on /anthropic/, streamed or buffered.
func TestAnthropicBridge_BedrockStopReason(t *testing.T) {
	t.Parallel()
	for sent, want := range map[string]string{
		"end_turn":                      "end_turn",
		"max_tokens":                    "max_tokens",
		"model_context_window_exceeded": "model_context_window_exceeded",
		"content_filtered":              "refusal",
		"guardrail_intervened":          "refusal",
	} {
		t.Run(sent, func(t *testing.T) {
			t.Parallel()
			v := cutOffVendors(t)[4]
			require.Equal(t, models.BEDROCK, v.vendor)
			h := v.harness(t, v.answers(bedrockStreamEnd(t, sent), bedrockAnswer(sent)), false)
			for _, stream := range []string{"true", "false"} {
				resp, got := h.post("/anthropic/primary/v1/messages",
					`{"model":"gpt-4o","max_tokens":64,"stream":`+stream+`,"messages":[{"role":"user","content":"hi"}]}`)
				require.Equal(t, http.StatusOK, resp.StatusCode, "stream=%s: %s", stream, got)
				assert.Contains(t, string(got), "hello", "stream=%s", stream)
				assert.Contains(t, string(got), `"stop_reason":"`+want+`"`, "stream=%s", stream)
			}
		})
	}
}

func bedrockAnswer(reason string) string {
	return `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"` + reason + `"}`
}

func bedrockStreamEnd(t *testing.T, reason string) string {
	return string(bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})) +
		string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": reason}))
}

// answers serves v's text and then end, or, to a buffered Bedrock call, the
// body buffered.
func (v cutOffVendor) answers(end, buffered string) http.HandlerFunc {
	if v.buffered != "" {
		v.buffered = buffered
	}
	return v.serve(true, func(w http.ResponseWriter, r *http.Request) {
		if v.buffered == "" || strings.HasSuffix(r.URL.Path, "-stream") {
			_, _ = io.WriteString(w, end)
		}
	})
}

// An older Ollama server sends no done_reason: its done marker is enough.
func TestOllamaAnswer_WithoutADoneReason(t *testing.T) {
	t.Parallel()
	for _, v := range cutOffVendors(t) {
		if v.vendor == models.OLLAMA {
			assertFinishReason(t, v, `{"model":"gpt-4o","message":{"role":"assistant","content":""},"done":true}`+"\n", "", "stop")
		}
	}
}

// assertFinishReason wants a whole answer with the finish reason from what
// answers serves.
func assertFinishReason(t *testing.T, v cutOffVendor, end, buffered, want string) {
	t.Helper()
	h := v.harness(t, v.answers(end, buffered), false)
	for path, model := range map[string]string{"/ai/primary/v1/chat/completions": "gpt-4o", "/v1/chat/completions": "primary/gpt-4o"} {
		for _, body := range []string{failoverStreamBody, failoverChatBody} {
			resp, got := h.post(path, strings.Replace(body, `"gpt-4o"`, `"`+model+`"`, 1))
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, got)
			assert.Contains(t, string(got), "hello", path)
			assert.Contains(t, string(got), `"finish_reason":"`+want+`"`, path)
			assert.NotContains(t, string(got), `"error"`, path)
		}
	}
}
