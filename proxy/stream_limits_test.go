package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// vendorStops ends a stream as its vendor does.
func (v cutOffVendor) stops(t *testing.T, w http.ResponseWriter) {
	if v.buffered == "" {
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":5,"total_tokens":12}}`+"\n\ndata: [DONE]\n\n")
		return
	}
	_, _ = w.Write(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}))
	_, _ = w.Write(bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 7, "outputTokens": 5, "totalTokens": 12}}))
}

// A stream that keeps moving runs past the limit of non-streamed calls, and
// past the idle limit.
func TestStreamLimits_SteadyStream(t *testing.T) {
	t.Parallel()
	for _, route := range endRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
				return v.serve(true, func(w http.ResponseWriter, _ *http.Request) {
					for i := 0; i < 24; i++ {
						time.Sleep(50 * time.Millisecond)
						_, _ = io.WriteString(w, v.text)
						w.(http.Flusher).Flush()
					}
					v.stops(t, w)
				})
			})
			h.proxy.config.LLMTimeout, h.proxy.config.StreamIdleTimeout = 200*time.Millisecond, 600*time.Millisecond
			resp, got, err := route.post(h)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, 25, strings.Count(got, "hello"))
			assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

// A vendor that goes silent is cut off at the idle limit, also before its
// headers and before its first byte, and one that never stops at the cap. The
// vendor's connection closes at once, and the span says which limit it was.
func TestStreamLimits_CutOff(t *testing.T) {
	const short, long = 400 * time.Millisecond, 30 * time.Second
	for _, route := range endRoutes()[1:] {
		for name, tc := range map[string]struct {
			idle, longest time.Duration
			serve         func(cutOffVendor) http.HandlerFunc
			want          streamEnd
		}{
			"idle, no headers":    {short, long, func(cutOffVendor) http.HandlerFunc { return vendorIdles }, streamIdled},
			"idle, no first byte": {short, long, func(v cutOffVendor) http.HandlerFunc { return v.serve(false, vendorIdles) }, streamIdled},
			"idle after text":     {short, long, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorIdles) }, streamIdled},
			"never stops":         {long, short, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, v.neverEnds) }, streamTooLong},
		} {
			t.Run(route.name+"/"+name, func(t *testing.T) {
				rec := withSpanRecorder(t)
				closed := make(chan time.Time, 1)
				h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
					serve := tc.serve(v)
					return func(w http.ResponseWriter, r *http.Request) {
						serve(w, r) // returns once the gateway has gone
						closed <- time.Now()
					}
				})
				h.proxy.config.StreamIdleTimeout, h.proxy.config.StreamMaxDuration = tc.idle, tc.longest
				start := time.Now()
				resp, got, err := route.post(h)
				switch {
				case !route.native:
					assertFailedBridge(t, err, got)
					if strings.HasPrefix(name, "idle, no") {
						assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
					}
				case name == "idle, no headers":
					assert.NoError(t, err)
					assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
				default:
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
				}
				select {
				case at := <-closed:
					assert.GreaterOrEqual(t, at.Sub(start), short)
				case <-time.After(5 * time.Second):
					t.Error("the vendor's connection is still open")
				}
				assert.Equal(t, http.StatusGatewayTimeout, waitForLogs(t, h, 1)[0].ResponseCode)
				require.Eventually(t, func() bool {
					for _, s := range rec.Ended() {
						if spanAttr(t, s.Attributes(), attrStreamEnd) == string(tc.want) {
							return true
						}
					}
					return false
				}, 5*time.Second, 10*time.Millisecond)
			})
		}
	}
}

// A client that reads slowly holds up the vendor. That is not the vendor
// being idle.
func TestStreamLimits_SlowClient(t *testing.T) {
	t.Parallel()
	for _, route := range endRoutesOf(t, "llm/call openai", "native bedrock") {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			const events = 100 // more than the gateway can write ahead of the client
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
				big := strings.Repeat("some words ", 6000)
				if v.buffered == "" {
					v.text = "data: " + openAIChunk("hello "+big, nil) + "\n\n"
				} else {
					v.text = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "hello " + big}}))
				}
				return v.serve(true, func(w http.ResponseWriter, _ *http.Request) {
					for i := 1; i < events; i++ {
						_, _ = io.WriteString(w, v.text)
					}
					v.stops(t, w)
				})
			})
			h.proxy.config.StreamIdleTimeout = 500 * time.Millisecond
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+route.path, strings.NewReader(route.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			for i, kv := 0, route.auth(h); i+1 < len(kv); i += 2 {
				req.Header.Set(kv[i], kv[i+1])
			}
			client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err == nil {
					err = conn.(*net.TCPConn).SetReadBuffer(64 << 10)
				}
				return conn, err
			}}}
			defer client.CloseIdleConnections()
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			time.Sleep(1500 * time.Millisecond)
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, events, strings.Count(string(got), "hello"))
			assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

// A buffered call streams from the inner hop, but its limit is that of every
// buffered call, never the idle limit.
func TestStreamLimits_BufferedCall(t *testing.T) {
	t.Parallel()
	answer := func(after time.Duration) http.HandlerFunc {
		whole := serveOpenAIText("slow but whole")
		return func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(after):
				whole(w, r)
			}
		}
	}
	for name, tc := range map[string]struct {
		after time.Duration
		want  int
	}{
		"slower than the idle limit": {800 * time.Millisecond, http.StatusOK},
		"slower than its own limit":  {time.Minute, http.StatusGatewayTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, answer(tc.after), serveOpenAIText("unused"), noFailover)
			c := h.proxy.config
			c.LLMTimeout, c.StreamIdleTimeout, c.StreamMaxDuration = 2*time.Second, 200*time.Millisecond, 400*time.Millisecond
			start := time.Now()
			resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
			assert.Equal(t, tc.want, resp.StatusCode, string(body))
			if tc.want == http.StatusOK {
				assert.Contains(t, string(body), "slow but whole")
			} else {
				assert.GreaterOrEqual(t, time.Since(start), 2*time.Second)
			}
			assert.Equal(t, tc.want, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

// A plain JSON answer to a streamed call is read whole for the response
// filters. One that a limit or its vendor cuts short is logged, and says why.
func TestStreamLimits_PlainJSONAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  http.HandlerFunc
		want int
	}{
		"idle":       {vendorIdles, http.StatusGatewayTimeout},
		"breaks off": {vendorBreaksOff, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,`)
				w.(http.Flusher).Flush()
				tc.end(w, r)
			}, serveOpenAIText("unused"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{networkResponseGuardrail()}
			})
			h.proxy.config.StreamIdleTimeout = 300 * time.Millisecond
			resp, body := h.post("/llm/call/primary/v1/chat/completions", failoverStreamBody)
			assert.Equal(t, tc.want, resp.StatusCode, string(body))
			assert.Equal(t, tc.want, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

func TestStreamLimits_Defaults(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]*Config{"no configuration": nil, "nothing set": {}, "a short LLMTimeout": {LLMTimeout: time.Second}} {
		assert.Equal(t, 5*time.Minute, c.streamIdleTimeout(), name)
		assert.Equal(t, 30*time.Minute, c.streamMaxDuration(), name)
	}
}

// Once a call is over nothing is left running, and a limit that did not end it
// is not blamed for its error.
func TestStreamLimits_Release(t *testing.T) {
	t.Parallel()
	p := &Proxy{config: &Config{}}
	l := p.limitStream(httptest.NewRequest(http.MethodPost, "/", nil))
	resp, err := l.answered(&http.Response{Body: io.NopCloser(strings.NewReader("x"))}, nil)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.False(t, l.idle.Stop(), "the idle timer runs only while the vendor is waited for")
	l.release()
	assert.False(t, l.max.Stop())
	assert.ErrorIs(t, l.ctx.Err(), context.Canceled)
	broken := errors.New("connection reset")
	assert.Equal(t, broken, l.failure(broken))
}
