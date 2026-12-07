package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// serveGeminiUsage answers generateContent and streamGenerateContent (a JSON
// array, or SSE with alt=sse) as Gemini does, with prompt 7 and candidates 1
// tokens and, when thoughts is set, 90 thinking tokens. The usage comes on the
// last chunk; the first carries a partial usageMetadata.
func serveGeminiUsage(thoughts bool) http.HandlerFunc {
	usage := `"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":1,"totalTokenCount":8}`
	if thoughts {
		usage = `"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":1,"thoughtsTokenCount":90,"totalTokenCount":98}`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		finish := `"STOP"`
		if strings.Contains(r.URL.Query().Get("$alt"), "enum-encoding=int") {
			finish = "1"
		}
		chunk0 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"o"}]}}],"usageMetadata":{"promptTokenCount":7},"modelVersion":"gemini-2.5-flash"}`
		chunk1 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"k"}]},"finishReason":` + finish + `}],` + usage + `,"modelVersion":"gemini-2.5-flash"}`
		switch {
		case strings.Contains(r.URL.Path, ":streamGenerateContent") && r.URL.Query().Get("alt") == "sse":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + chunk0 + "\r\n\r\ndata: " + chunk1 + "\r\n\r\n"))
		case strings.Contains(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[" + chunk0 + ",\r\n" + chunk1 + "]"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chunk1))
		}
	}
}

// usageOf reads the OpenAI-shaped usage of a chat completion, or of the
// stream's chunk that carries it.
func usageOf(t *testing.T, body []byte, stream bool) CompletionUsage {
	t.Helper()
	if !stream {
		var resp struct {
			Usage CompletionUsage `json:"usage"`
		}
		require.NoError(t, json.Unmarshal(body, &resp), string(body))
		return resp.Usage
	}
	var usage *CompletionUsage
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var chunk ChatCompletionChunk
		require.NoError(t, json.Unmarshal([]byte(data), &chunk), data)
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
	}
	require.NotNil(t, usage, "no chunk carries usage: %s", body)
	return *usage
}

// The OpenAI-shaped usage of a Gemini thinking model on /ai and /v1, buffered
// and streamed, Google AI and Vertex: the thinking tokens are reported as
// completion_tokens_details.reasoning_tokens and counted in completion_tokens
// and total_tokens (TAS-58), as OpenAI reports a reasoning model's. A model
// without thinking gets no completion_tokens_details. The inner hop's record
// (analytics, budgets) counts the thinking tokens as response tokens either
// way, unchanged.
func TestGeminiReasoningTokens_OpenAIUsage(t *testing.T) {
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		for _, thoughts := range []bool{true, false} {
			name := string(vendor) + "/no-thinking"
			if thoughts {
				name = string(vendor) + "/thinking"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newFailoverHarness(t, serveGeminiUsage(thoughts), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = vendor
					primary.DefaultModel = "gemini-2.5-flash"
					primary.Failover = models.LLMFailover{}
					if vendor == models.VERTEX {
						primary.APIKey = vertexTestToken
						primary.APIEndpoint += vertexEndpointSuffix
					}
				})
				calls := 0
				for _, route := range []struct{ path, model string }{
					{"/ai/primary/v1/chat/completions", "gemini-2.5-flash"},
					{"/v1/chat/completions", "primary/gemini-2.5-flash"},
				} {
					for _, stream := range []bool{false, true} {
						body := `{"model":"` + route.model + `","messages":[{"role":"user","content":"hi"}]}`
						if stream {
							body = `{"model":"` + route.model + `","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
						}
						resp, out := h.post(route.path, body)
						require.Equal(t, http.StatusOK, resp.StatusCode, "%s stream=%v: %s", route.path, stream, out)
						calls++
						usage := usageOf(t, out, stream)
						assert.Equal(t, 7, usage.PromptTokens, "%s stream=%v", route.path, stream)
						if thoughts {
							assert.Equal(t, 91, usage.CompletionTokens, "%s stream=%v", route.path, stream)
							assert.Equal(t, 98, usage.TotalTokens, "%s stream=%v", route.path, stream)
							require.NotNil(t, usage.CompletionTokensDetails, "%s stream=%v: %s", route.path, stream, out)
							assert.Equal(t, 90, usage.CompletionTokensDetails.ReasoningTokens, "%s stream=%v", route.path, stream)
						} else {
							assert.Equal(t, 1, usage.CompletionTokens, "%s stream=%v", route.path, stream)
							assert.Equal(t, 8, usage.TotalTokens, "%s stream=%v", route.path, stream)
							assert.Nil(t, usage.CompletionTokensDetails, "%s stream=%v", route.path, stream)
							assert.NotContains(t, string(out), "completion_tokens_details", "%s stream=%v", route.path, stream)
						}
					}
				}

				// The inner hop's records are as before: thinking tokens
				// count as response tokens there already.
				h.proxy.waitForAnalyzers()
				require.Eventually(t, func() bool { return len(h.chatRecords()) == calls }, 5*time.Second, 20*time.Millisecond)
				recs := h.chatRecords()
				for _, rec := range recs {
					assert.Equal(t, 7, rec.PromptTokens)
					if thoughts {
						assert.Equal(t, 91, rec.ResponseTokens)
					} else {
						assert.Equal(t, 1, rec.ResponseTokens)
					}
				}
			})
		}
	}
}

// observe keeps the last thoughtsTokenCount it sees and ignores objects
// without one; a request with no holder records nothing.
func TestGeminiThoughts_Observe(t *testing.T) {
	var g geminiThoughts
	g.observe([]byte(`{"usageMetadata":{"promptTokenCount":7}}`))
	assert.Zero(t, g.n.Load(), "no thoughtsTokenCount, nothing recorded")
	g.observe([]byte(`{"usageMetadata":{"thoughtsTokenCount":5}}`))
	g.observe([]byte(`{"usageMetadata":{"thoughtsTokenCount":12}}`))
	assert.EqualValues(t, 12, g.n.Load(), "the last count wins")
	var none *geminiThoughts
	none.observe([]byte(`{"usageMetadata":{"thoughtsTokenCount":5}}`)) // no holder: no panic
}
