package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// Tyk: the prompt tokens written to the cache are reported, streamed and not.
func TestCacheWriteTokens(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102,"prompt_tokens_details":{"cached_tokens":40,"cache_write_tokens":30}}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if !stream {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+usage+`}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n"+`data: {"choices":[],`+usage+"}\n\ndata: [DONE]\n\n")
			}))
			defer srv.Close()
			llm, err := New(WithToken("k"), WithBaseURL(srv.URL), WithModel("m"), WithHTTPClient(srv.Client()))
			require.NoError(t, err)
			var opts []llms.CallOption
			if stream {
				opts = append(opts, llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
			}
			got, err := llm.GenerateContent(t.Context(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")}, opts...)
			require.NoError(t, err)
			info := got.Choices[0].GenerationInfo
			assert.Equal(t, 100, info["PromptTokens"])
			assert.Equal(t, 40, info["PromptCachedTokens"])
			assert.Equal(t, 30, info["PromptCacheWriteTokens"])
		})
	}
}
