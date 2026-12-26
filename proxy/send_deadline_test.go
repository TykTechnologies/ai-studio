package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// withServerTimeouts moves h onto the server Start would run, with these read
// and write timeouts. The loopback hop goes through it too.
func (h *failoverHarness) withServerTimeouts(timeout time.Duration) {
	h.t.Helper()
	h.moveServer(timeout, func(*http.Server) {})
}

// moveServer is withServerTimeouts with a change to the server. Its connections
// have small buffers: a client that stops reading is noticed after little text.
func (h *failoverHarness) moveServer(timeout time.Duration, change func(*http.Server)) {
	h.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(h.t, err)
	c := h.proxy.config
	c.ServerReadTimeout, c.ServerWriteTimeout = timeout, timeout
	h.port = ln.Addr().(*net.TCPAddr).Port
	c.Port = h.port
	srv := h.proxy.newServer(serveWithRecorder(h.proxy.Handler(), h.recorder))
	srv.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		_ = conn.(*net.TCPConn).SetWriteBuffer(16 << 10)
		return ctx
	}
	change(srv)
	go func() { _ = srv.Serve(ln) }()
	cleanupOnce(h.t, func() {
		_ = srv.Close()
		servingInto(h.recorder).Wait() // Close does not wait for the handlers
	})
}

// floods streams text until the gateway has gone, and then closes closed.
func (v cutOffVendor) floods(t *testing.T, closed chan struct{}) http.HandlerFunc {
	more := v.bigText(t, strings.Repeat("some words ", 1000))
	return v.serve(true, func(w http.ResponseWriter, r *http.Request) {
		defer close(closed)
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, more); err != nil {
				return
			}
		}
	})
}

// stallUntil sends a request, never reads the answer, and waits for the
// vendor's connection to close, which it may not do before timeout.
func (h *failoverHarness) stallUntil(route endRoute, closed <-chan struct{}, timeout time.Duration) {
	h.t.Helper()
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(h.port))
	require.NoError(h.t, err)
	h.t.Cleanup(func() { _ = conn.Close() })
	require.NoError(h.t, conn.(*net.TCPConn).SetReadBuffer(4<<10))
	req, err := http.NewRequest(http.MethodPost, "http://gateway"+route.path, strings.NewReader(route.body))
	require.NoError(h.t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	for i, kv := 0, route.auth(h); i+1 < len(kv); i += 2 {
		req.Header.Set(kv[i], kv[i+1])
	}
	start := time.Now()
	require.NoError(h.t, req.Write(conn))
	select {
	case <-closed:
		assert.GreaterOrEqual(h.t, time.Since(start), timeout*9/10, "the client had the write timeout to go on")
	case <-time.After(20 * time.Second):
		h.t.Error("the vendor's connection is still open")
	}
}

// bigText is one event of v's stream with a long text.
func (v cutOffVendor) bigText(t *testing.T, text string) string {
	if v.buffered == "" {
		return "data: " + openAIChunk(text, nil) + "\n\n"
	}
	return string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": text}}))
}

// A stream outlasts the server's read and write timeouts on every route, also
// when its vendor pauses for longer than they are.
func TestSendDeadline_HealthyStream(t *testing.T) {
	t.Parallel()
	const timeout = 500 * time.Millisecond
	const more = 10 // events with "hello", after the one v.serve sends
	for _, route := range endRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
				return v.serve(true, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(3 * timeout)
					for range more {
						_, _ = io.WriteString(w, v.bigText(t, "hello"))
						w.(http.Flusher).Flush()
						time.Sleep(timeout / 5)
					}
					v.stops(t, w)
				})
			})
			h.withServerTimeouts(timeout)
			resp, got, err := route.post(h)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, 1+more, strings.Count(got, "hello"), got)
			assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

// bufferedRoutes are endRoutes asked for a whole answer.
func bufferedRoutes() []endRoute {
	routes := endRoutes()
	for i := range routes {
		routes[i].body = strings.Replace(routes[i].body, `"stream":true,`, "", 1)
		routes[i].path = strings.Replace(routes[i].path, "/llm/stream/", "/llm/rest/", 1)
		routes[i].path = strings.Replace(routes[i].path, "converse-stream", "converse", 1)
	}
	return routes
}

// answersAfter answers a buffered call, or the stream a bridge's driver asks for instead.
func (v cutOffVendor) answersAfter(t *testing.T, after time.Duration, text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(after):
		}
		if v.buffered == "" && bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", v.contentType)
			for part := range slices.Chunk([]byte(text), 10_000) {
				_, _ = io.WriteString(w, v.bigText(t, string(part)))
			}
			v.stops(t, w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if v.buffered != "" {
			fmt.Fprintf(w, `{"output":{"message":{"role":"assistant","content":[{"text":%q}]}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":5,"totalTokens":12}}`, text)
			return
		}
		fmt.Fprintf(w, `{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":5,"total_tokens":12}}`, text)
	}
}

// An answer that arrives long after the write timeout is delivered whole.
func TestSendDeadline_LateAnswer(t *testing.T) {
	t.Parallel()
	const timeout = time.Second
	text := strings.Repeat("some words ", 10_000)
	for _, route := range bufferedRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.answersAfter(t, 3*timeout, text) })
			h.withServerTimeouts(timeout)
			resp, got, err := route.post(h)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.True(t, strings.Contains(got, text), "%d bytes", len(got))
		})
	}
}

// A call that reaches GATEWAY_TIMEOUT is answered 504, with a write timeout as
// long (the default) or shorter.
func TestSendDeadline_TimedOutCall(t *testing.T) {
	t.Parallel()
	const limit = time.Second
	for name, write := range map[string]time.Duration{"equal": limit, "shorter": limit / 4} {
		for _, route := range bufferedRoutes() {
			t.Run(name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				h := route.harness(t, func(cutOffVendor) http.HandlerFunc { return vendorIdles })
				h.proxy.config.LLMTimeout = limit
				h.withServerTimeouts(write)
				resp, got, err := route.post(h)
				require.NoError(t, err)
				assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode, got)
			})
		}
	}
}

// The attempts of a failover together may take longer than the write timeout.
func TestSendDeadline_Failover(t *testing.T) {
	t.Parallel()
	const timeout = 500 * time.Millisecond
	slowly := func(serve http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(2 * timeout)
			serve(w, r)
		}
	}
	for name, body := range map[string]string{"buffered": failoverChatBody, "streamed": failoverStreamBody} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, slowly(serveStatus(http.StatusServiceUnavailable)), slowly(serveOpenAIText("fallback")), nil)
			h.withServerTimeouts(timeout)
			resp, got := h.post("/ai/primary/v1/chat/completions", body)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Contains(t, string(got), `"finish_reason":"stop"`)
			assert.Equal(t, "fallback", resp.Header.Get("X-Tyk-Served-LLM"))
		})
	}
}

// A client that stops reading is let go, and with it the vendor.
func TestSendDeadline_StalledClient(t *testing.T) {
	t.Parallel()
	const timeout = 300 * time.Millisecond
	for _, route := range endRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			closed := make(chan struct{})
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.floods(t, closed) })
			h.withServerTimeouts(timeout)
			h.stallUntil(route, closed, timeout)
		})
	}
}

// The host of Handler may have a server without a write timeout: a client that
// stops reading is let go there too.
func TestSendDeadline_HostWithoutWriteTimeout(t *testing.T) {
	t.Parallel()
	const timeout = 300 * time.Millisecond
	assert.Equal(t, 10*time.Minute, (&Config{}).serverWriteTimeout(), "where the host sets none")
	for _, route := range endRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			closed := make(chan struct{})
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.floods(t, closed) })
			h.moveServer(timeout, func(srv *http.Server) { srv.WriteTimeout = 0 })
			h.stallUntil(route, closed, timeout)
		})
	}
}

// On such a host the deadline of an LLM answer is gone once it is sent: another
// route on the same connection can answer later than that.
func TestLimitSending_LeavesNoDeadlineBehind(t *testing.T) {
	t.Parallel()
	const timeout = 500 * time.Millisecond
	p := &Proxy{config: &Config{ServerWriteTimeout: timeout}}
	srv := httptest.NewServer(p.limitSending(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools/x" {
			time.Sleep(2 * timeout)
		}
		_, _ = io.WriteString(w, r.RemoteAddr)
	}), "/v1/"))
	defer srv.Close()
	var conns []string
	for _, path := range []string{"/llm/x", "/tools/x"} {
		resp, err := srv.Client().Get(srv.URL + path)
		require.NoError(t, err, path)
		conn, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, err, path)
		conns = append(conns, string(conn))
	}
	assert.Equal(t, conns[0], conns[1], "not the same connection")
}

// A host's writer that can't set deadlines still gets its answer.
func TestSendDeadline_WriterWithoutDeadlines(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"buffered": failoverChatBody, "streamed": failoverStreamBody} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIText("hello"), serveOpenAIText("unused"), noFailover)
			req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			require.Error(t, http.NewResponseController(w).SetWriteDeadline(time.Time{}))
			serveWithRecorder(h.proxy.Handler(), h.recorder).ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), `"finish_reason":"stop"`)
			waitForLogs(t, h, 1)
		})
	}
}

// brokenDeadlines is a host's writer that sets its first works deadlines and
// then fails.
type brokenDeadlines struct {
	*httptest.ResponseRecorder
	works int
}

func (w *brokenDeadlines) SetWriteDeadline(time.Time) error {
	if w.works--; w.works < 0 {
		return io.ErrClosedPipe
	}
	return nil
}

// Nothing is written without a deadline, and a stream ends then.
func TestSendDeadline_WriterWhoseDeadlinesFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		works           int
		first, second   int // bytes the two writes report
		firstErr, flush error
	}{
		// The first deadline is the one limitSending clears.
		{"before a write", 1, 0, 0, io.ErrClosedPipe, io.ErrClosedPipe},
		{"after a write", 2, 5, 0, io.ErrClosedPipe, io.ErrClosedPipe},
		{"before the next write", 3, 5, 0, nil, io.ErrClosedPipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &brokenDeadlines{httptest.NewRecorder(), tc.works}
			p := &Proxy{config: &Config{}}
			p.limitSending(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n, err := w.Write([]byte("first"))
				assert.Equal(t, tc.first, n)
				assert.ErrorIs(t, err, tc.firstErr)
				n, err = w.Write([]byte("second"))
				assert.Equal(t, tc.second, n)
				assert.ErrorIs(t, err, io.ErrClosedPipe)
				assert.ErrorIs(t, http.NewResponseController(w).Flush(), tc.flush)
			}), "/v1/").ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/llm/x", nil))
			assert.Equal(t, "first"[:tc.first], w.Body.String())
			assert.False(t, w.Flushed)
		})
	}
	for _, route := range endRoutesOf(t, "native openai", "native bedrock") {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			const limit = 10 * time.Second
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorIdles) })
			h.limit(limit)
			req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body))
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			for i, kv := 0, route.auth(h); i+1 < len(kv); i += 2 {
				req.Header.Set(kv[i], kv[i+1])
			}
			w := &brokenDeadlines{httptest.NewRecorder(), 1}
			start := time.Now()
			serveWithRecorder(h.proxy.Handler(), h.recorder).ServeHTTP(w, req)
			assert.Less(t, time.Since(start), limit, "the stream went on until its limit")
			assert.Empty(t, w.Body.String())
			waitForLogs(t, h, 1)
		})
	}
}

// serveLimited runs handler behind limitSending on a server with that write
// timeout. protocol is "http/1", "http/1 tls" or "http/2".
func serveLimited(t *testing.T, protocol string, timeout time.Duration, handler http.HandlerFunc) *httptest.Server {
	p := &Proxy{config: &Config{ServerWriteTimeout: timeout}}
	srv := httptest.NewUnstartedServer(p.limitSending(handler, "/v1/"))
	srv.Config.WriteTimeout = timeout
	if protocol == "http/1" {
		srv.Start()
	} else {
		srv.EnableHTTP2 = protocol == "http/2"
		srv.StartTLS()
	}
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv
}

func TestLimitSending(t *testing.T) {
	t.Parallel()
	const timeout = 500 * time.Millisecond
	read := func(srv *httptest.Server, path string) (int, string, error) {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), err
	}
	late := func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(2 * timeout)
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = io.WriteString(w, "late")
	}
	for _, protocol := range []string{"http/1", "http/1 tls", "http/2"} {
		t.Run(protocol+"/late answer", func(t *testing.T) {
			t.Parallel()
			srv := serveLimited(t, protocol, timeout, late)
			for _, path := range []string{"/llm/x", "/v1/x"} { // on one connection
				status, body, err := read(srv, path)
				assert.NoError(t, err, path)
				assert.Equal(t, http.StatusGatewayTimeout, status, path)
				assert.Equal(t, "late", body, path)
			}
			// Every other route keeps the server's write timeout.
			_, _, err := read(srv, "/tools/x")
			assert.Error(t, err)
		})
		t.Run(protocol+"/pauses", func(t *testing.T) {
			t.Parallel()
			srv := serveLimited(t, protocol, timeout, func(w http.ResponseWriter, _ *http.Request) {
				for range 2 {
					_, _ = io.WriteString(w, "x")
					time.Sleep(timeout * 3 / 2) // also between a write and its flush
					w.(http.Flusher).Flush()
					time.Sleep(timeout * 3 / 2)
				}
			})
			_, body, err := read(srv, "/llm/x")
			assert.NoError(t, err)
			assert.Equal(t, "xx", body)
		})
		t.Run(protocol+"/abort", func(t *testing.T) {
			t.Parallel()
			srv := serveLimited(t, protocol, timeout, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				abortStream(w, r)
			})
			_, _, err := read(srv, "/llm/x")
			assert.Error(t, err)
		})
		for name, flush := range map[string]bool{"streamed": true, "not streamed": false} {
			t.Run(protocol+"/stalled client, "+name, func(t *testing.T) {
				t.Parallel()
				took := make(chan time.Duration, 1)
				srv := serveLimited(t, protocol, timeout, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(2 * timeout)
					start, part := time.Now(), make([]byte, 1<<20)
					for err := error(nil); err == nil; {
						if _, err = w.Write(part); err == nil && flush {
							err = http.NewResponseController(w).Flush()
						}
					}
					took <- time.Since(start)
				})
				resp, err := srv.Client().Get(srv.URL + "/llm/x")
				require.NoError(t, err)
				defer resp.Body.Close()
				select {
				case d := <-took:
					assert.GreaterOrEqual(t, d, timeout*9/10)
				case <-time.After(10 * time.Second):
					t.Error("still sending")
				}
			})
		}
	}
}

// A client that takes an unflushed answer in small steps has the write timeout
// in all, not for every step.
func TestLimitSending_SlowClientOfAWholeAnswer(t *testing.T) {
	t.Parallel()
	const timeout = 400 * time.Millisecond
	failed := make(chan bool, 1)
	srv := serveLimited(t, "http/1", timeout, func(w http.ResponseWriter, _ *http.Request) {
		part := make([]byte, 64<<10)
		for range 1600 { // 100 MB
			if _, err := w.Write(part); err != nil {
				failed <- true
				return
			}
		}
		failed <- false
	})
	resp, err := srv.Client().Get(srv.URL + "/llm/x")
	require.NoError(t, err)
	defer resp.Body.Close()
	go func() {
		for part := make([]byte, 256<<10); ; time.Sleep(20 * time.Millisecond) {
			if _, err := io.ReadFull(resp.Body, part); err != nil {
				return
			}
		}
	}()
	select {
	case got := <-failed:
		assert.True(t, got)
	case <-time.After(20 * time.Second):
		t.Error("still sending")
	}
}

// The client of a cut-off Bedrock stream does not wait for the token estimate,
// which takes long for a long answer. The test holds the estimate up.
func TestBedrockNativeStream_EndsBeforeTheEstimate(t *testing.T) {
	requireSerial(t)
	route := endRoutesOf(t, "native bedrock")[0]
	h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorBreaksOff) })

	loadEstimateEncoding()
	select {
	case <-estimateEncoding.done:
	case <-time.After(time.Minute):
		t.Skip("the tokenizer is still loading, and would write what this test changes")
	}
	loaded, wait, waited := estimateEncoding.done, estimateEncodingWait, estimateEncoding.waited.Load()
	held := make(chan struct{})
	estimateEncoding.done, estimateEncodingWait = held, time.Minute
	estimateEncoding.waited.Store(false)
	release := sync.OnceFunc(func() { close(held) })
	tooLong := time.AfterFunc(10*time.Second, release)
	defer func() {
		release()
		servingInto(h.recorder).Wait()
		h.proxy.waitForAnalyzers()
		estimateEncoding.done, estimateEncodingWait = loaded, wait
		estimateEncoding.waited.Store(waited)
	}()

	_, _, err := route.post(h)
	assert.True(t, tooLong.Stop(), "the client waited for the estimate")
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	release()
	var records []models.LLMChatRecord
	require.Eventually(t, func() bool { return h.db.Find(&records).Error == nil && len(records) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Positive(t, records[0].ResponseTokens)
}
