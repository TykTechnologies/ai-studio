package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadHeaderTimeout(t *testing.T) {
	assert.Equal(t, DefaultReadHeaderTimeout, ReadHeaderTimeout(0))
	assert.Equal(t, DefaultReadHeaderTimeout, ReadHeaderTimeout(5*time.Minute))
	assert.Equal(t, 10*time.Second, ReadHeaderTimeout(10*time.Second), "never longer than ReadTimeout")

	p := &Proxy{config: &Config{Port: 9999}}
	srv := p.newServer(http.NotFoundHandler())
	assert.Equal(t, DefaultReadHeaderTimeout, srv.ReadHeaderTimeout)
	assert.Equal(t, ":9999", srv.Addr)
}

// chunked sends body with no declared length, so only reading it finds the size.
type chunked struct{ io.Reader }

func capRequest(t *testing.T, h http.Handler, path string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, body)
	if _, ok := body.(chunked); ok {
		r.ContentLength = -1
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestLimitRequestBody(t *testing.T) {
	const limit = 1024
	p := &Proxy{config: &Config{MaxRequestBodyBytes: limit}}

	var got []byte
	var readErr error
	// A handler answering a read failure its own way, as the route handlers do.
	h := p.limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, readErr = io.ReadAll(r.Body)
		if readErr != nil {
			w.Header().Set("Content-Length", "11")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad request"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	t.Run("a declared length over the cap is refused unread", func(t *testing.T) {
		got = nil
		w := capRequest(t, h, "/llm/rest/x/v1/chat/completions", bytes.NewReader(make([]byte, limit+1)))
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Equal(t, "close", w.Header().Get("Connection"))
		assert.Nil(t, got, "handler must not run")
	})

	t.Run("an undeclared body over the cap answers 413 whatever the handler wrote", func(t *testing.T) {
		w := capRequest(t, h, "/llm/rest/x/v1/chat/completions", chunked{bytes.NewReader(make([]byte, 4*limit))})
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		var mbe *http.MaxBytesError
		assert.True(t, errors.As(readErr, &mbe))
		assert.Len(t, got, limit, "reads stop at the cap")
		assert.Empty(t, w.Header().Get("Content-Length"), "the handler's headers are dropped")
		assert.Contains(t, w.Body.String(), "request body too large")
		assert.NotContains(t, w.Body.String(), "bad request")
	})

	t.Run("a body of exactly the cap passes", func(t *testing.T) {
		for _, body := range []io.Reader{bytes.NewReader(make([]byte, limit)), chunked{bytes.NewReader(make([]byte, limit))}} {
			w := capRequest(t, h, "/llm/rest/x/v1/chat/completions", body)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.NoError(t, readErr)
			assert.Len(t, got, limit)
		}
	})

	t.Run("the 413 has the route's error shape", func(t *testing.T) {
		cases := map[string]func(t *testing.T, body []byte){
			"/ai/x/v1/chat/completions": func(t *testing.T, body []byte) {
				var e OAIErrorResponse
				require.NoError(t, json.Unmarshal(body, &e))
				require.NotNil(t, e.Error)
				assert.Equal(t, "invalid_request_error", e.Error.Type)
			},
			"/v1/chat/completions": func(t *testing.T, body []byte) {
				var e OAIErrorResponse
				require.NoError(t, json.Unmarshal(body, &e))
				require.NotNil(t, e.Error)
			},
			"/anthropic/x/v1/messages": func(t *testing.T, body []byte) {
				assert.Equal(t, "request_too_large", anthropicErrorType(t, body))
			},
			"/x/claude-code/v1/messages": func(t *testing.T, body []byte) {
				assert.Equal(t, "request_too_large", anthropicErrorType(t, body))
			},
			"/tools/x/mcp": func(t *testing.T, body []byte) {
				assert.Contains(t, string(body), "request body too large")
			},
		}
		for path, check := range cases {
			t.Run(path, func(t *testing.T) {
				w := capRequest(t, h, path, bytes.NewReader(make([]byte, limit+1)))
				assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
				check(t, w.Body.Bytes())
			})
		}
	})

	t.Run("no body passes untouched", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/tools/x/mcp/sse", nil)
		var sawWriter http.ResponseWriter
		w := httptest.NewRecorder()
		p.limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { sawWriter = w })).ServeHTTP(w, r)
		assert.Same(t, w, sawWriter.(*httptest.ResponseRecorder))
	})
}

func TestMaxRequestBodyBytesDefault(t *testing.T) {
	assert.Equal(t, int64(64<<20), (*Config)(nil).maxRequestBodyBytes())
	assert.Equal(t, int64(64<<20), (&Config{}).maxRequestBodyBytes())
	assert.Equal(t, int64(10), (&Config{MaxRequestBodyBytes: 10}).maxRequestBodyBytes())
}

// TestBodyCap_LiveRoutes: through the whole handler, a body over the cap is
// refused before the vendor is called, and one just under it (a large inline
// image) is served, buffered and streamed.
func TestBodyCap_LiveRoutes(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("served in full"), serveStatus(500), nil)
	const limit = 256 << 10
	h.proxy.config.MaxRequestBodyBytes = limit
	srv := httptest.NewServer(h.proxy.Handler())
	t.Cleanup(srv.Close)

	// body is a chat request padded with an inline image to size bytes.
	body := func(stream bool, size int) string {
		head := `{"model":"gpt-4o","stream":` + map[bool]string{true: "true", false: "false"}[stream] +
			`,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`
		tail := `"}}]}]}`
		return head + strings.Repeat("A", size-len(head)-len(tail)) + tail
	}
	post := func(path, b string) (int, string) {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+h.apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}

	for _, path := range []string{"/llm/rest/primary/v1/chat/completions", "/llm/stream/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		before := len(h.primaryVendor.calls())
		code, out := post(path, body(false, limit+1))
		assert.Equal(t, http.StatusRequestEntityTooLarge, code, "%s: %s", path, out)
		assert.Len(t, h.primaryVendor.calls(), before, "%s: the vendor is never called", path)
	}

	code, out := post("/llm/rest/primary/v1/chat/completions", body(false, limit-1024))
	require.Equal(t, http.StatusOK, code, out)
	assert.Contains(t, out, "served in full")

	code, out = post("/llm/stream/primary/v1/chat/completions", body(true, limit-1024))
	require.Equal(t, http.StatusOK, code, out)
	assert.Contains(t, out, "[DONE]")
}

// TestStripClientHeaders: each denylisted client header is stripped before
// the vendor call, on the REST and the stream path, and vendor feature
// headers pass.
func TestStripClientHeaders(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("headers checked"), serveStatus(500), nil)
	h.proxy.strippedHeaders = newHeaderMatcher(defaultStrippedClientHeaders, []string{"X-Custom-Secret", "x-internal-*"})

	stripped := map[string]string{
		"X-Api-Key":            "caller-anthropic-key",
		"Api-Key":              "caller-azure-key",
		"X-Goog-Api-Key":       "caller-google-key",
		"X-Amz-Security-Token": "caller-aws-token",
		"OpenAI-Organization":  "org-other",
		"OpenAI-Project":       "proj-other",
		"X-Goog-User-Project":  "other-project",
		"Cookie":               "session=caller",
		"Forwarded":            "for=10.0.0.1",
		"X-Forwarded-For":      "10.0.0.1",
		"X-Forwarded-Host":     "internal.example",
		"X-Real-Ip":            "10.0.0.1",
		"Proxy-Authorization":  "Basic Y2FsbGVy",
		"X-Custom-Secret":      "configured",
		"X-Internal-Tenant":    "configured prefix",
	}
	kept := map[string]string{
		"Anthropic-Beta":              "prompt-caching-2024-07-31",
		"Anthropic-Version":           "2023-06-01",
		"OpenAI-Beta":                 "assistants=v2",
		"X-Stainless-Package-Version": "1.0.0",
	}
	var headers []string
	for k, v := range stripped {
		headers = append(headers, k, v)
	}
	for k, v := range kept {
		headers = append(headers, k, v)
	}

	for _, tc := range []struct{ name, path, body string }{
		{"rest", "/llm/rest/primary/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`},
		{"stream", "/llm/stream/primary/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(h.primaryVendor.calls())
			resp, body := h.post(tc.path, tc.body, headers...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
			calls := h.primaryVendor.calls()
			require.Len(t, calls, before+1)
			got := calls[len(calls)-1].Headers
			for k := range stripped {
				assert.Empty(t, got.Values(k), "%s must not reach the vendor", k)
			}
			for k, v := range kept {
				assert.Equal(t, v, got.Get(k), "%s must reach the vendor", k)
			}
			assert.Equal(t, "Bearer primary-vendor-key", got.Get("Authorization"), "the vendor's own credential replaces the caller's")
		})
	}
}
