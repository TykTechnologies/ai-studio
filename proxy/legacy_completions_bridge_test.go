package proxy

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// vhgj.234: the legacy /ai/{llm}/v1/completions bridge called the vendor
// directly, so no request or response guardrail ran and nothing was logged
// or charged. It now goes through the /llm/call/ hop like chat. The proxy
// package serves both AI Studio and the Microgateway, so this covers both.

const legacyCompletionBody = `{"model":"gpt-4o","prompt":"Say this is a test!","max_tokens":20}`

func TestLegacyCompletions_RequestGuardrailBlocksBeforeUpstream(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		f := forbiddenResponseGuardrail()
		f.ResponseFilter = false
		primary.Filters = []*models.Filter{f}
	})
	resp, got := h.post("/ai/primary/v1/completions", `{"model":"gpt-4o","prompt":"a FORBIDDEN prompt"}`)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
	assert.Equal(t, "invalid_request_error", decodeOAIError(t, got).Type)
	assert.Empty(t, h.primaryVendor.calls(), "a blocked prompt must not reach the vendor")

	// A clean prompt on the same LLM passes.
	resp, got = h.post("/ai/primary/v1/completions", legacyCompletionBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
}

func TestLegacyCompletions_ResponseGuardrail(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"all clear", "FORBIDDEN answer"} {
		h := newFailoverHarness(t, serveOpenAIText(answer), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{guardrailWithFailMode("")}
		})
		resp, got := h.post("/ai/primary/v1/completions", legacyCompletionBody)
		if answer == "all clear" {
			require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
			var out CompletionResponse
			require.NoError(t, json.Unmarshal(got, &out), string(got))
			assert.Equal(t, "text_completion", out.Object)
			require.Len(t, out.Choices, 1)
			assert.Equal(t, answer, out.Choices[0].Text)
			continue
		}
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
		assert.NotContains(t, string(got), "FORBIDDEN")
	}
}

// A clean call answers as before, and the inner hop logs and charges it.
func TestLegacyCompletions_LoggedAndCharged(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("This is a test!"), serveOpenAIText("never"), noFailover)
	h.addPrice("gpt-4o", models.OPENAI, 0.000001)

	resp, got := h.post("/ai/primary/v1/completions", legacyCompletionBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
	var out CompletionResponse
	require.NoError(t, json.Unmarshal(got, &out), string(got))
	assert.Equal(t, "text_completion", out.Object)
	assert.Equal(t, "gpt-4o", out.Model)
	require.Len(t, out.Choices, 1)
	assert.Equal(t, "This is a test!", out.Choices[0].Text)
	assert.Equal(t, "stop", out.Choices[0].FinishReason)

	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Equal(t, "/v1/chat/completions", calls[0].Path)
	var sent ChatCompletionRequest
	require.NoError(t, json.Unmarshal(calls[0].Body, &sent))
	assert.Equal(t, []Message{{Role: "user", Content: "Say this is a test!"}}, sent.Messages)
	assert.Equal(t, "Bearer primary-vendor-key", calls[0].Headers.Get("Authorization"))

	waitForAnalytics(t, h.db, 1)
	require.Eventually(t, func() bool { return len(h.proxyLogs()) == 1 }, 5*time.Second, 20*time.Millisecond)
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	// The fake vendor's stream carries no usage, so the inner hop counts
	// the prompt itself; it is charged at $1/1M input tokens, stored in the
	// x10000 cost unit.
	require.Positive(t, recs[0].PromptTokens)
	assert.InDelta(t, float64(recs[0].PromptTokens)*0.000001*10000, recs[0].Cost, 1e-9)
}

// Streaming stays refused, now as an OpenAI error.
func TestLegacyCompletions_StreamRefused(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), noFailover)
	resp, got := h.post("/ai/primary/v1/completions", `{"model":"gpt-4o","prompt":"hi","stream":true}`)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
	assert.Equal(t, "Streaming is not supported", decodeOAIError(t, got).Message)
	assert.Empty(t, h.primaryVendor.calls())
}
