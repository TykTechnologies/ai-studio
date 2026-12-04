// tests/integration/streaming_content_length_test.go
//
// TAS-82: the Microgateway sends a streamed request upstream with a
// Content-Length, as it does a buffered one. Anthropic on Azure AI Foundry
// answers a request without one (chunked over HTTP/1.1) with
// 400 no_content_length_header.
package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type upstreamFraming struct {
	contentLength    int64
	header           string
	transferEncoding []string
	bodyLen          int
}

func TestStreamingUpstreamContentLength(t *testing.T) {
	var mu sync.Mutex
	var seen []upstreamFraming
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, upstreamFraming{r.ContentLength, r.Header.Get("Content-Length"), r.TransferEncoding, len(body)})
		mu.Unlock()
		if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no_content_length_header"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4\","+
			"\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4\","+
			"\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],"+
			"\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":1,\"total_tokens\":12}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)
	baseURL := setupStreamingMetricsTest(t, upstream.URL)

	body := `{"model":"gpt-4","stream":true,"stream_options":{"include_usage":true},` +
		`"messages":[{"role":"user","content":"hello"}]}`
	for _, route := range []string{"/llm/stream/sse-model/v1/chat/completions", "/llm/call/sse-model/v1/chat/completions"} {
		status, respBody := gatewayPost(t, baseURL+route, streamingTestToken, body)
		require.Equal(t, http.StatusOK, status, "%s: %s", route, respBody)
		require.Contains(t, string(respBody), "hello", route)

		mu.Lock()
		got := seen[len(seen)-1]
		mu.Unlock()
		assert.Empty(t, got.transferEncoding, "%s: no Transfer-Encoding upstream", route)
		assert.Equal(t, int64(got.bodyLen), got.contentLength, "%s: ContentLength is the forwarded body's length", route)
		assert.Equal(t, strconv.Itoa(got.bodyLen), got.header, "%s: Content-Length header", route)
	}
}
