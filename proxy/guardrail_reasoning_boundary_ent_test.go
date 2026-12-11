//go:build enterprise

package proxy

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// midsommar-clean-tz79 with the built-in secrets detector: a GitHub token at
// the end of the reasoning, followed by the answer, is blocked in a whole
// body and in a stream.
func TestBuiltinSecrets_TokenAtReasoningAnswerBoundary(t *testing.T) {
	filter := func() *models.Filter {
		f := builtinGuardrail("secrets", guardrails.CategorySecrets, guardrails.ActionBlock, guardrails.ScopeAllMessages)
		f.ResponseFilter = true
		f.Config["stream"] = map[string]any{"evaluate_every_chars": 1}
		return f
	}
	cases := []struct {
		name, route, contentType, req, body string
	}{
		{"whole", "/llm/rest/primary/v1/messages", "application/json",
			`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			`{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"key ` + boundaryToken + `","signature":"s"},{"type":"text","text":"all fine here"}]}`},
		{"stream", "/llm/stream/primary/v1/messages", "text/event-stream",
			`{"model":"m","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"key " + boundaryToken + "\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"all fine here\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, serveBody(tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.ANTHROPIC
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{filter()}
			})
			resp, got := h.post(tc.route, tc.req)
			assert.NotContains(t, string(got), boundaryToken)
			if tc.contentType == "text/event-stream" {
				require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
				assert.Contains(t, string(got), "blocked by filter")
			} else {
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
			}
		})
	}
}
