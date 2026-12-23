package googleai

// Tyk: the client without a cached content connection (withoutCacheConn).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/generative-ai-go/genai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

type headerTransport struct{ requests int }

func (h *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	h.requests++
	r = r.Clone(r.Context())
	r.Header.Set("X-Own-Client", "yes")
	return http.DefaultTransport.RoundTrip(r)
}

// An API key, a custom endpoint and the caller's own HTTP client still work,
// for chat and for embeddings.
func TestClientSettingsStillApply(t *testing.T) {
	var got []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "mbed") {
			_, _ = w.Write([]byte(`{"embeddings":[{"values":[1,2]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":1}]}`))
	}))
	t.Cleanup(srv.Close)
	endpoint := func(o *Options) { o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL+"/gw")) }
	own := &headerTransport{}

	for name, opts := range map[string][]Option{
		"API key":                    {WithAPIKey("k"), endpoint},
		"API key, thought signature": {WithAPIKey("k"), WithThoughtSignatures(), endpoint},
		"own HTTP client":            {WithAPIKey("k"), WithHTTPClient(&http.Client{Transport: own}), endpoint},
	} {
		t.Run(name, func(t *testing.T) {
			got = nil
			g, err := New(context.Background(), opts...)
			require.NoError(t, err)
			defer g.Close()
			resp, err := g.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")})
			require.NoError(t, err)
			assert.Equal(t, "hi", resp.Choices[0].Content)
			vecs, err := g.CreateEmbedding(context.Background(), []string{"a"})
			require.NoError(t, err)
			assert.Equal(t, [][]float32{{1, 2}}, vecs)

			require.Len(t, got, 2)
			for _, r := range got {
				assert.True(t, strings.HasPrefix(r.URL.Path, "/gw/"), r.URL.Path)
				if strings.HasPrefix(name, "API key") {
					assert.Equal(t, "k", r.Header.Get("X-Goog-Api-Key"))
				} else {
					assert.Equal(t, "yes", r.Header.Get("X-Own-Client"))
				}
			}
		})
	}
}

// Contradictory credentials are still refused, though genai's own check is
// skipped: New checks them when it builds the HTTP client.
func TestContradictoryCredentialsAreRefused(t *testing.T) {
	two := func(o *Options) {
		o.ClientOptions = append(o.ClientOptions, option.WithCredentialsJSON([]byte(`{"type":"authorized_user"}`)))
	}
	for _, extra := range [][]Option{nil, {WithThoughtSignatures()}} {
		_, err := New(context.Background(), append([]Option{WithAPIKey("k"), two}, extra...)...)
		require.ErrorContains(t, err, "multiple credential options")
	}
}

// A client leaves no goroutines behind, closed or not, and a cached content
// call fails instead of dialing.
func TestNoCacheConnection(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 30; i++ {
		g, err := New(context.Background(), WithAPIKey("k"))
		require.NoError(t, err)
		if i == 0 {
			_, err = g.client.GetCachedContent(context.Background(), "cachedContents/x")
			require.ErrorIs(t, err, errNoCacheConn)
		}
	}
	assert.Eventually(t, func() bool { return runtime.NumGoroutine() < before+15 }, 5*time.Second, 10*time.Millisecond)

	// The reason for SkipDialSettingsValidation. If this starts to pass, drop it.
	opts := withoutCacheConn([]option.ClientOption{option.WithAPIKey("k"), option.WithHTTPClient(http.DefaultClient)})
	checked := opts[:len(opts)-1]
	require.IsType(t, internaloption.SkipDialSettingsValidation(), opts[len(opts)-1])
	_, err := genai.NewClient(context.Background(), checked...)
	require.ErrorContains(t, err, "incompatible with WithConnPool")
}
