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
	ends := map[string]string{ // what follows the text "hello"
		"openai": `data: {"id":"c","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n",
		"anthropic": "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":3}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		"google": `{"candidates":[{"finishReason":2}]}]`,
		"ollama": `{"model":"gpt-4o","message":{"role":"assistant","content":""},"done":true,"done_reason":"length"}` + "\n",
		"bedrock": string(bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})) +
			string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "max_tokens"})),
	}
	vendors := cutOffVendors(t)
	require.Len(t, vendors, len(ends))
	for _, v := range vendors {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			assertFinishReason(t, v, ends[v.name], `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"max_tokens"}`, "length")
		})
	}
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

// assertFinishReason serves v's text and then end (or, to a buffered Bedrock
// call, the body buffered), and wants a whole answer with the finish reason.
func assertFinishReason(t *testing.T, v cutOffVendor, end, buffered, want string) {
	t.Helper()
	if v.buffered != "" {
		v.buffered = buffered
	}
	h := v.harness(t, v.serve(true, func(w http.ResponseWriter, r *http.Request) {
		if v.buffered == "" || strings.HasSuffix(r.URL.Path, "-stream") {
			_, _ = io.WriteString(w, end)
		}
	}), false)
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
