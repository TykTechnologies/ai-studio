package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// lengthSeen is what an upstream saw of one request's framing.
type lengthSeen struct {
	path             string
	proto            int
	contentLength    int64
	header           string // the Content-Length header as received
	transferEncoding []string
	body             []byte
}

// lengthStrictVendor answers like Anthropic on Azure AI Foundry: a request
// with no Content-Length, or sent chunked, gets 400 no_content_length_header.
// Every other request goes to serve.
type lengthStrictVendor struct {
	mu    sync.Mutex
	seen  []lengthSeen
	serve http.HandlerFunc
}

func (v *lengthStrictVendor) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	v.mu.Lock()
	v.seen = append(v.seen, lengthSeen{
		path: r.URL.Path, proto: r.ProtoMajor, contentLength: r.ContentLength,
		header: r.Header.Get("Content-Length"), transferEncoding: r.TransferEncoding, body: body,
	})
	v.mu.Unlock()
	if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"no_content_length_header"}}`))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	v.serve(w, r)
}

func (v *lengthStrictVendor) last(t *testing.T) lengthSeen {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	require.NotEmpty(t, v.seen, "the upstream was called")
	return v.seen[len(v.seen)-1]
}

// assertFramed checks the upstream got a Content-Length equal to the body it
// read, and no chunked encoding.
func assertFramed(t *testing.T, got lengthSeen, route string) {
	t.Helper()
	assert.Empty(t, got.transferEncoding, "%s: no Transfer-Encoding upstream", route)
	assert.Equal(t, int64(len(got.body)), got.contentLength, "%s: ContentLength is the forwarded body's length", route)
	assert.Equal(t, strconv.Itoa(len(got.body)), got.header, "%s: Content-Length header", route)
	assert.NotZero(t, len(got.body), "%s: a body was forwarded", route)
}

const (
	anthropicStreamBody = `{"model":"claude-sonnet-5","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	anthropicCallBody   = `{"model":"claude-sonnet-5","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
)

func newLengthStrictHarness(t *testing.T, mutate func(primary *models.LLM)) (*failoverHarness, *lengthStrictVendor) {
	t.Helper()
	vendor := &lengthStrictVendor{serve: serveAnthropic(t)}
	h := newFailoverHarness(t, vendor.handler, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "claude-sonnet-5"
		if mutate != nil {
			mutate(primary)
		}
	})
	return h, vendor
}

// TAS-82: a streamed request reaches the upstream with a Content-Length, on
// every route that streams upstream, as a buffered one always did. Anthropic
// on Azure AI Foundry refuses a request without one.
func TestStreamingUpstream_SendsContentLength(t *testing.T) {
	t.Parallel()
	h, vendor := newLengthStrictHarness(t, nil)

	cases := []struct{ route, body string }{
		{"/llm/stream/primary/v1/messages", anthropicStreamBody},
		{"/llm/call/primary/v1/messages", anthropicStreamBody},
		{"/llm/call/primary/v1/messages", anthropicCallBody}, // buffered, for comparison
		{"/llm/rest/primary/v1/messages", anthropicCallBody},
		// The bridge always streams upstream, whatever the client asked for.
		{"/ai/primary/v1/chat/completions", `{"model":"claude-sonnet-5","messages":[{"role":"user","content":"hi"}]}`},
		{"/ai/primary/v1/chat/completions", `{"model":"claude-sonnet-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/chat/completions", `{"model":"primary/claude-sonnet-5","messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/chat/completions", `{"model":"primary/claude-sonnet-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range cases {
		name := tc.route + " stream=" + strconv.FormatBool(strings.Contains(tc.body, `"stream":true`))
		resp, out := h.post(tc.route, tc.body)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, out)
		assertFramed(t, vendor.last(t), name)
	}
}

// A request guardrail that rewrites the body changes its length; the
// upstream gets the rewritten body with the rewritten length.
func TestStreamingUpstream_ContentLengthAfterRequestRewrite(t *testing.T) {
	t.Parallel()
	h, vendor := newLengthStrictHarness(t, func(primary *models.LLM) {
		primary.Filters = []*models.Filter{redactGuardrail("all_user")}
	})
	body := `{"model":"claude-sonnet-5","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"my SECRET is here"}]}`
	for _, route := range []string{"/llm/stream/primary/v1/messages", "/llm/call/primary/v1/messages"} {
		resp, out := h.post(route, body)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route, out)
		got := vendor.last(t)
		assertFramed(t, got, route)
		assert.Contains(t, string(got.body), "[REDACTED]", route)
		assert.NotContains(t, string(got.body), "SECRET is", route)
		assert.NotEqual(t, len(body), len(got.body), "%s: the rewrite changed the length", route)
	}
}

// Over HTTP/2 a request without a length carries no content-length at all;
// the upstream must still get one. Not parallel: it swaps the package's
// upstream transport for one that trusts the test server.
func TestStreamingUpstream_ContentLengthOverHTTP2(t *testing.T) {
	vendor := &lengthStrictVendor{serve: serveAnthropic(t)}
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(vendor.handler))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	cleanupOnce(t, upstream.Close)

	prev := upstreamTransport
	upstreamTransport = upstream.Client().Transport
	t.Cleanup(func() { upstreamTransport = prev })

	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "claude-sonnet-5"
		primary.APIEndpoint = upstream.URL
	})
	for _, route := range []string{"/llm/stream/primary/v1/messages", "/llm/call/primary/v1/messages"} {
		resp, out := h.post(route, anthropicStreamBody)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route, out)
		got := vendor.last(t)
		require.Equal(t, 2, got.proto, "%s: the upstream hop is HTTP/2", route)
		assertFramed(t, got, route)
	}
}
