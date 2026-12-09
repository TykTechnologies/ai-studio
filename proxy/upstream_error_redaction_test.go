package proxy

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func TestSanitizeTransportErr(t *testing.T) {
	inner := &url.Error{Op: "Post", URL: "https://generativelanguage.googleapis.com/v1beta/models/m:streamGenerateContent?alt=sse&key=SECRET", Err: timeoutErr{}}

	got := sanitizeTransportErr(inner)
	assert.Equal(t, `Post "https://generativelanguage.googleapis.com/v1beta/models/m:streamGenerateContent": `+timeoutErr{}.Error(), got.Error())
	assert.ErrorIs(t, got, inner, "still unwraps to the original")
	assert.Equal(t, http.StatusGatewayTimeout, upstreamTransportStatus(got), "a timeout is still seen as one")

	wrapped := sanitizeTransportErr(errors.Join(errors.New("outer"), inner))
	assert.NotContains(t, wrapped.Error(), "SECRET")
	assert.NotContains(t, wrapped.Error(), "alt=sse")
	assert.Contains(t, wrapped.Error(), "outer")

	noQuery := &url.Error{Op: "Post", URL: "http://x/y", Err: io.EOF}
	assert.Same(t, error(noQuery), sanitizeTransportErr(noQuery), "nothing to redact: unchanged")
	plain := errors.New("connection refused")
	assert.Same(t, plain, sanitizeTransportErr(plain))
}

// captureLogs sends slog's default logger and zerolog's global logger to a
// buffer for the rest of the test. Process-wide, so the test must be serial.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	requireSerial(t)
	buf := &lockedBuffer{}
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	prevZlog := zlog.Logger
	zlog.Logger = zerolog.New(buf)
	t.Cleanup(func() {
		slog.SetDefault(prevSlog)
		zlog.Logger = prevZlog
	})
	return buf
}

const googleStreamPath = "/v1beta/models/gemini-2.0-flash:streamGenerateContent"
const googleStreamBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

// C-H3 + C-L1: the Google AI key travels in x-goog-api-key only, the
// client's own key= is never forwarded, and when the upstream drops the
// connection neither the client's body, the gateway's log nor the proxy
// log row carries a key or the upstream URL's query.
func TestGoogleAIStream_KeyHeaderOnlyAndTransportErrorRedacted(t *testing.T) {
	logs := captureLogs(t)
	var drop atomic.Bool
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if drop.Load() {
			conn, _, err := w.(http.Hijacker).Hijack()
			require.NoError(t, err)
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]}}]}\n\n")
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.GOOGLEAI
		primary.APIKey = "google-vendor-key"
		primary.Failover = models.LLMFailover{}
	})
	path := "/llm/stream/primary" + googleStreamPath + "?alt=sse&key=" + url.QueryEscape(h.apiKey)

	resp, body := h.post(path, googleStreamBody, "x-goog-api-key", h.apiKey)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)
	assert.Equal(t, "google-vendor-key", calls[0].Headers.Get("x-goog-api-key"))
	assert.Equal(t, "alt=sse", calls[0].Query, "neither the vendor key nor the client's key is in the URL")

	drop.Store(true)
	resp, body = h.post(path, googleStreamBody, "x-goog-api-key", h.apiKey)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "failed to make upstream request for streaming")

	waitForProxyLog(t, h.db, h.app.ID, http.StatusBadGateway)
	h.proxy.waitForAnalyzers()
	var row models.ProxyLog
	require.NoError(t, h.db.Where("app_id = ? AND response_code = ?", h.app.ID, http.StatusBadGateway).First(&row).Error)
	require.Contains(t, logs.String(), "failed to make upstream request for streaming", "the failure is logged")

	for where, text := range map[string]string{"client body": string(body), "proxy log row": row.ResponseBody, "gateway log": logs.String()} {
		for _, secret := range []string{"google-vendor-key", h.apiKey, "key=", "alt=sse"} {
			assert.NotContains(t, text, secret, where)
		}
	}
}

// A redirect from the vendor on a stream goes back to the caller as it
// came; the gateway never follows it (and so never sends the request and
// its credential to the redirect target).
func TestStream_UpstreamRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	target := newFakeVendor(t, func(w http.ResponseWriter, r *http.Request) { followed.Add(1) })
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.server.URL+"/elsewhere", http.StatusFound)
	}

	t.Run("generic", func(t *testing.T) {
		h := newFailoverHarness(t, redirect, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
		})
		resp, body := postNoRedirect(t, h, "/llm/stream/primary/v1/chat/completions", failoverStreamBody)
		assert.Equal(t, http.StatusFound, resp.StatusCode, string(body))
		assert.Equal(t, target.server.URL+"/elsewhere", resp.Header.Get("Location"))
	})
	t.Run("bedrock", func(t *testing.T) {
		resp, body := bedrockStreamAgainst(t, redirect)
		assert.Equal(t, http.StatusFound, resp.StatusCode, string(body))
	})
	assert.Zero(t, followed.Load(), "the redirect target was contacted")
}

// bedrockStreamAgainst sends one Bedrock native stream request through a
// gateway whose Bedrock LLM points at serve.
func bedrockStreamAgainst(t *testing.T, serve http.HandlerFunc) (*http.Response, []byte) {
	t.Helper()
	h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.BEDROCK
		primary.Failover = models.LLMFailover{}
		primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
	})
	return postNoRedirect(t, h, "/llm/stream/primary/model/anthropic.claude-3-haiku/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`)
}

// postNoRedirect is h.post with a client that does not follow redirects
// itself, so a redirect the gateway returns is seen as one.
func postNoRedirect(t *testing.T, h *failoverHarness, path, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{CheckRedirect: neverFollowRedirects}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, b
}
