package googleai

// Tyk: tests for SignatureTransport and WithThoughtSignatures on the Google
// AI client.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// A Google AI client with WithThoughtSignatures (Studio Chat) gets the
// signature in the tool call ID and sends it back on the model's
// functionCall part, buffered and streamed, still authenticated with its key.
func TestThoughtSignatures_GoogleAIClient(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		keys = append(keys, r.Header.Get("X-Goog-Api-Key")+r.URL.Query().Get("key"))
		n := len(bodies)
		mu.Unlock()
		part := `{"text":"sunny"}`
		if n == 1 {
			part = `{"functionCall":{"name":"f","args":{"city":"Paris"}},"thoughtSignature":"U0lH"}`
		}
		resp := `{"candidates":[{"content":{"role":"model","parts":[` + part + `]},"finishReason":1}]}`
		switch {
		case r.URL.Query().Get("alt") == "sse":
			w.Header().Set("Content-Type", "text/event-stream")
			resp = "data: " + resp + "\n\n"
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			resp = "[" + resp + "]"
		}
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)

	for _, stream := range []bool{false, true} {
		bodies, keys = nil, nil
		g, err := New(context.Background(), WithAPIKey("k1"), WithThoughtSignatures(), func(o *Options) {
			o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL))
		})
		require.NoError(t, err)
		opts := []llms.CallOption{llms.WithModel("gemini-3.5-flash")}
		if stream {
			opts = append(opts, llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
		}
		ask := llms.TextParts(llms.ChatMessageTypeHuman, "weather?")
		resp, err := g.GenerateContent(context.Background(), []llms.MessageContent{ask}, opts...)
		require.NoError(t, err, "stream=%v", stream)
		require.Len(t, resp.Choices[0].ToolCalls, 1)
		call := resp.Choices[0].ToolCalls[0]
		sig, ok := DecodeSignatureID(call.ID)
		require.True(t, ok, "stream=%v", stream)
		assert.Equal(t, "U0lH", sig)
		assert.JSONEq(t, `{"city":"Paris"}`, call.FunctionCall.Arguments)

		_, err = g.GenerateContent(context.Background(), []llms.MessageContent{
			ask,
			{Role: llms.ChatMessageTypeAI, Parts: []llms.ContentPart{call}},
			{Role: llms.ChatMessageTypeTool, Parts: []llms.ContentPart{llms.ToolCallResponse{ToolCallID: call.ID, Name: "f", Content: "sunny"}}},
		}, opts...)
		require.NoError(t, err)

		require.Len(t, bodies, 2)
		var req map[string]any
		require.NoError(t, json.Unmarshal([]byte(bodies[1]), &req))
		assert.Contains(t, bodies[1], `"thoughtSignature":"U0lH"`, "stream=%v", stream)
		assert.NotContains(t, bodies[1], ThoughtSignatureArg)
		assert.Equal(t, []string{"k1", "k1"}, keys, "still authenticated with the key")
	}
}
