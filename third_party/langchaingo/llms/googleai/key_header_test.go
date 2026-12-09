package googleai

// Tyk: the API key travels in the x-goog-api-key header only, so a
// transport error, which quotes the request URL, never carries it (C-H3).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

func TestAPIKeyInHeaderOnly(t *testing.T) {
	var mu sync.Mutex
	var headerKeys, queries []string
	drop := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headerKeys = append(headerKeys, r.Header.Get("X-Goog-Api-Key"))
		queries = append(queries, r.URL.RawQuery)
		d := drop
		mu.Unlock()
		if d {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":1}]}`))
	}))
	t.Cleanup(srv.Close)

	for name, extra := range map[string][]Option{
		"thought signatures (chat)": {WithThoughtSignatures()},
		"plain (embeddings)":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			headerKeys, queries, drop = nil, nil, false
			mu.Unlock()
			opts := append([]Option{WithAPIKey("SECRET-KEY"), func(o *Options) {
				o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL))
			}}, extra...)
			g, err := New(context.Background(), opts...)
			require.NoError(t, err)
			ask := []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")}

			_, err = g.GenerateContent(context.Background(), ask, llms.WithModel("gemini-2.0-flash"))
			require.NoError(t, err)
			mu.Lock()
			assert.Equal(t, []string{"SECRET-KEY"}, headerKeys)
			assert.NotContains(t, queries[0], "key=")
			drop = true
			mu.Unlock()

			_, err = g.GenerateContent(context.Background(), ask, llms.WithModel("gemini-2.0-flash"))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "SECRET-KEY")
		})
	}
}
