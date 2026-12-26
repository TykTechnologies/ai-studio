package proxy

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/middleware"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// postCut is post for a stream that may break off: what came of the body, and
// how reading it ended (nil: normally).
func (h *failoverHarness) postCut(client *http.Client, base, path, body string, headers ...string) (*http.Response, string, error) {
	h.t.Helper()
	if base == "" {
		base = "http://127.0.0.1:" + strconv.Itoa(h.port)
	}
	req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	require.NoError(h.t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := client.Do(req)
	require.NoError(h.t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	return resp, string(got), err
}

// brokenCall is a stream of one format, broken off by the vendor.
type brokenCall struct {
	name, path, body, contentType string
	vendor                        models.Vendor
	whole                         string // the whole stream
	first                         int    // length of the first event with text
}

func brokenCalls() []brokenCall {
	var out []brokenCall
	for _, c := range callStreamCases() {
		at := strings.Index(c.body, "Sure.")
		end := strings.IndexAny(c.body[at:], "\n")
		if c.contentType == "text/event-stream" {
			end++
		}
		out = append(out, brokenCall{c.name, "/llm/stream/primary" + c.path, c.reqBody, c.contentType, c.vendor,
			strings.ReplaceAll(c.body, "{ARG}", "EXFIL"), at + end + 1})
	}
	return out
}

func brokenCallNamed(t *testing.T, name string) brokenCall {
	t.Helper()
	calls := brokenCalls()
	at := slices.IndexFunc(calls, func(c brokenCall) bool { return c.name == name })
	require.GreaterOrEqual(t, at, 0, name)
	return calls[at]
}

func brokenHarness(t *testing.T, c brokenCall, start string, filters ...*models.Filter) *failoverHarness {
	return newFailoverHarness(t, brokenStream(c.contentType, []byte(start)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = c.vendor
		primary.Failover = models.LLMFailover{}
		primary.Filters = filters
	})
}

// recordedOnce checks that the broken call was recorded, once and as a failure.
func (h *failoverHarness) recordedOnce() {
	h.t.Helper()
	waitForProxyLog(h.t, h.db, h.app.ID, http.StatusBadGateway)
	h.proxy.waitForAnalyzers()
	assert.Len(h.t, h.proxyLogs(), 1)
	assert.LessOrEqual(h.t, len(h.chatRecords()), 1)
}

// When the vendor's connection breaks in the middle of a stream, the client's
// breaks too, in every format, with and without a filter and with and without
// text before. Nothing is lost of what was sent, and what no filter has read
// is not sent.
func TestBrokenStream_BreaksTheClients(t *testing.T) {
	t.Parallel()
	for _, c := range brokenCalls() {
		for _, filtered := range []bool{false, true} {
			call := strings.Index(c.whole, "EXFIL") + len("EXFIL")
			for name, start := range map[string]string{
				"nothing sent": "", "after text": c.whole[:c.first], "in a tool call": c.whole[:call],
			} {
				t.Run(c.name+"/"+name+"/filtered="+strconv.FormatBool(filtered), func(t *testing.T) {
					t.Parallel()
					var filters []*models.Filter // each harness saves its own
					if filtered {
						filters = append(filters, streamCallGuardrail(true))
					}
					h := brokenHarness(t, c, start, filters...)
					resp, got, err := h.postCut(http.DefaultClient, "", c.path, c.body)
					assert.Equal(t, http.StatusOK, resp.StatusCode)
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					if filtered {
						assert.True(t, strings.HasPrefix(start, got), got)
						assert.NotContains(t, got, "EXFIL")
					} else {
						assert.Equal(t, start, got)
					}
					if start != "" {
						assert.Contains(t, got, "Sure.")
					}
					h.recordedOnce()
				})
			}
		}
	}
}

// A failure the vendor reported before its connection broke is the stream's
// end too, also when the gateway builds the event anew.
func TestBrokenStream_AfterAReportedFailure(t *testing.T) {
	t.Parallel()
	const path, body = "/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`
	whole := responsesSSE("response.output_text.delta", `"delta":"Sure."`) +
		responsesSSE("response.failed", `"response":{"id":"resp_abc","status":"failed","error":{"code":"server_error","message":"try again"},"other":"EXTRA"}`)
	for _, filtered := range []bool{false, true} {
		t.Run("filtered="+strconv.FormatBool(filtered), func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, brokenStream("text/event-stream", []byte(whole)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				if filtered {
					primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
				}
			})
			_, got, err := h.postCut(http.DefaultClient, "", path, body)
			require.NoError(t, err)
			assert.Contains(t, got, "try again")
			assert.Equal(t, !filtered, strings.Contains(got, "EXTRA"))
		})
	}
}

// The end of a Google JSON array is its closing bracket, not the last event.
func TestBrokenStream_JSONArrayEnd(t *testing.T) {
	t.Parallel()
	c := brokenCallNamed(t, "google json array")
	const last = `[{"candidates":[{"content":{"parts":[{"text":"Sure."}]},"finishReason":"STOP"}]}`
	for name, tc := range map[string]struct {
		rest  string
		whole bool
	}{
		"no bracket":          {"", false},
		"in the next element": {`,{"candidates":[]`, false},
		"whole":               {"\n]\n", true},
	} {
		for _, filters := range [][]*models.Filter{nil, {forbiddenResponseGuardrail()}} {
			t.Run(name+"/filtered="+strconv.FormatBool(filters != nil), func(t *testing.T) {
				t.Parallel()
				h := brokenHarness(t, c, last+tc.rest, filters...)
				_, got, err := h.postCut(http.DefaultClient, "", c.path, c.body)
				want := last + tc.rest
				if tc.whole {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, io.ErrUnexpectedEOF)
					if filters != nil {
						want = last // no filter has read the rest
					}
				}
				assert.Equal(t, want, got)
				h.recordedOnce()
			})
		}
	}
}

// A call the hold still has is not with the client, whatever ended before it.
func TestUnsentEvents_HeldCall(t *testing.T) {
	t.Parallel()
	framer, hold, text := newEventFramer("text/event-stream"), newToolCallHold("anthropic"), newStreamText("anthropic")
	for _, ev := range framer.feed([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")) {
		hold.observe(ev)
	}
	assert.False(t, unsentEvents(framer, hold, text, nil))
	assert.False(t, unsentEvents(framer, nil, text, nil))
	for _, ev := range framer.feed([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"send\",\"input\":{}}}\n\n")) {
		hold.observe(ev)
	}
	assert.True(t, unsentEvents(framer, hold, text, nil))
}

// An answer that ended without showing anything is held for the last check. If
// the vendor's connection breaks then, the client has none of it, so its stream
// breaks.
func TestBrokenStream_AnswerStillHeld(t *testing.T) {
	t.Parallel()
	ends := map[string]string{
		"openai parallel": "data: [DONE]\n\n",
		"anthropic":       "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		"responses":       "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n",
		"google sse":      "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n",
		"ollama":          "{\"done\":true}\n",
	}
	for _, c := range brokenCalls() {
		end, ok := ends[c.name]
		if !ok {
			continue
		}
		delete(ends, c.name)
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := brokenHarness(t, c, end, forbiddenResponseGuardrail())
			_, got, err := h.postCut(http.DefaultClient, "", c.path, c.body)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.Empty(t, got)
			h.recordedOnce()
		})
	}
	assert.Empty(t, ends)
}

// A last event that came whole but for its blank line is not sent either when
// the filters never read it.
func TestBrokenStream_UnreadTailStaysBack(t *testing.T) {
	t.Parallel()
	c := brokenCallNamed(t, "openai parallel")
	h := brokenHarness(t, c, c.whole[:c.first]+"data: "+openAIChunk("FORBIDDEN", nil)+"\n", forbiddenResponseGuardrail())
	_, got, err := h.postCut(http.DefaultClient, "", c.path, c.body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.NotContains(t, got, "FORBIDDEN")
	h.recordedOnce()
}

// A client that has the whole answer gets a normal end, however the vendor's
// connection ended; so does one whose vendor ended early but cleanly, as
// without the gateway.
func TestBrokenStream_NormalEnds(t *testing.T) {
	t.Parallel()
	for _, c := range brokenCalls() {
		if c.contentType == "application/json" {
			continue // the array's closing bracket is its end
		}
		for _, filters := range [][]*models.Filter{nil, {forbiddenResponseGuardrail()}} {
			t.Run(c.name+"/filtered="+strconv.FormatBool(filters != nil), func(t *testing.T) {
				t.Parallel()
				h := brokenHarness(t, c, c.whole, filters...)
				_, got, err := h.postCut(http.DefaultClient, "", c.path, c.body)
				require.NoError(t, err)
				// The gateway may write an event's members in another order.
				assert.Equal(t, framedEvents(c.contentType, c.whole), framedEvents(c.contentType, got))

				h = newFailoverHarness(t, dribble(c.contentType, c.whole[:c.first]), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = c.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = filters
				})
				_, got, err = h.postCut(http.DefaultClient, "", c.path, c.body)
				require.NoError(t, err)
				assert.Equal(t, c.whole[:c.first], got)
			})
		}
	}
}

func TestBrokenStream_BedrockNative(t *testing.T) {
	t.Parallel()
	whole := string(bedrockStream(t, "Sure.", `{"b":"EXFIL"}`))
	ends := frameEnds(t, whole)
	inCall := (ends[3] + ends[4]) / 2 // in the event with the call's arguments
	held := string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})) +
		string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}))
	for name, c := range map[string]struct {
		start, want string
		filter      func() *models.Filter
		ends        bool
	}{
		"nothing sent":             {"", "", nil, false},
		"after text":               {whole[:ends[1]], whole[:ends[1]], nil, false},
		"after text, filtered":     {whole[:ends[1]], whole[:ends[1]], forbiddenResponseGuardrail, false},
		"in an event":              {whole[:inCall], whole[:inCall], nil, false},
		"in an event, filtered":    {whole[:inCall], whole[:ends[3]], forbiddenResponseGuardrail, false},
		"in a tool call, filtered": {whole[:ends[4]], whole[:ends[2]], func() *models.Filter { return streamCallGuardrail(true) }, false},
		"ended, still held":        {held, "", forbiddenResponseGuardrail, false},
		"whole":                    {whole, whole, nil, true},
		"whole, filtered":          {whole, whole, forbiddenResponseGuardrail, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var filters []*models.Filter
			if c.filter != nil {
				filters = append(filters, c.filter())
			}
			h := bedrockHarness(t, &bedrockRecorder{handler: brokenStream("application/vnd.amazon.eventstream", []byte(c.start))}, filters...)
			_, got, err := h.postCut(http.DefaultClient, "", "/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
				"Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
			if c.ends {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			}
			assert.Equal(t, c.want, got)
			require.Eventually(t, func() bool { return len(h.proxyLogs()) > 0 }, 10*time.Second, 20*time.Millisecond)
			h.proxy.waitForAnalyzers()
			assert.Len(t, h.proxyLogs(), 1)
		})
	}
}

// framedEvents is each event of a stream: its name and its decoded data.
func framedEvents(contentType, stream string) [][2]any {
	f := newEventFramer(contentType)
	events := f.feed([]byte(stream))
	if ev := f.flush(); ev != nil {
		events = append(events, *ev)
	}
	var out [][2]any
	for _, ev := range events {
		var data any
		if json.Unmarshal(ev.data, &data) != nil {
			data = string(ev.data)
		}
		out = append(out, [2]any{ev.name, data})
	}
	return out
}

// frameEnds is where each event of a Bedrock stream ends.
func frameEnds(t *testing.T, stream string) []int {
	t.Helper()
	var ends []int
	for at := 0; at < len(stream); {
		at += int(binary.BigEndian.Uint32([]byte(stream[at:])))
		ends = append(ends, at)
	}
	require.Equal(t, len(stream), ends[len(ends)-1])
	return ends
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// opaqueWriter hides the server's writer, as a host's middleware may.
type opaqueWriter struct{ w http.ResponseWriter }

func (o opaqueWriter) Header() http.Header         { return o.w.Header() }
func (o opaqueWriter) Write(b []byte) (int, error) { return o.w.Write(b) }
func (o opaqueWriter) WriteHeader(status int)      { o.w.WriteHeader(status) }
func (o opaqueWriter) Flush()                      { _ = http.NewResponseController(o.w).Flush() }

// The client's connection breaks behind gin and its recovery too, as on the
// Microgateway, over HTTP/2, and behind a writer that hides the server's.
func TestBrokenStream_Servers(t *testing.T) {
	t.Parallel()
	c := brokenCallNamed(t, "openai parallel")
	c.path = "/llm/call/primary/v1/chat/completions"
	start := c.whole[:c.first]
	const plain, overTLS, http2 = "http", "https", "http2"
	serve := func(t *testing.T, wrap func(http.Handler) http.Handler, wire string) (string, error) {
		h := brokenHarness(t, c, start)
		srv := httptest.NewUnstartedServer(wrap(serveWithRecorder(h.proxy.Handler(), h.recorder)))
		if wire == plain {
			srv.Start()
		} else {
			srv.EnableHTTP2 = wire == http2
			srv.StartTLS()
		}
		t.Cleanup(srv.Close)
		resp, got, err := h.postCut(srv.Client(), srv.URL, c.path, c.body)
		assert.Equal(t, wire == http2, resp.ProtoMajor == 2)
		h.recordedOnce()
		return got, err
	}
	finished := make(chan struct{}, 2)
	viaGin := func(next http.Handler) http.Handler {
		gin.SetMode(gin.ReleaseMode)
		router := gin.New()
		router.Use(middleware.Recovery(), func(c *gin.Context) { c.Next(); finished <- struct{}{} })
		router.Any("/llm/*path", gin.WrapH(next))
		return router
	}
	for _, wire := range []string{plain, overTLS, http2} {
		t.Run("gin/"+wire, func(t *testing.T) {
			got, err := serve(t, viaGin, wire)
			switch wire {
			case plain:
				assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
			case http2:
				assert.ErrorContains(t, err, "stream error")
			default:
				// The record with the body's end fails on the deadline, so the
				// client may see a TLS error first.
				assert.Error(t, err)
			}
			assert.Equal(t, start, got)
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("the middleware around the handler did not finish")
			}
		})
	}
	t.Run("http2/other streams go on", func(t *testing.T) {
		h := brokenHarness(t, c, start)
		opened, broken := make(chan struct{}), make(chan struct{})
		inner := serveWithRecorder(h.proxy.Handler(), h.recorder)
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/other" {
				inner.ServeHTTP(w, r)
				return
			}
			_, _ = w.Write([]byte("one "))
			w.(http.Flusher).Flush()
			close(opened)
			<-broken
			_, _ = w.Write([]byte("two " + r.RemoteAddr))
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		t.Cleanup(srv.Close)
		other, err := srv.Client().Get(srv.URL + "/other")
		require.NoError(t, err)
		defer other.Body.Close()
		<-opened
		var sameConn bool
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { sameConn = i.Reused }}
			return srv.Client().Transport.RoundTrip(r.WithContext(httptrace.WithClientTrace(r.Context(), trace)))
		})}
		_, got, err := h.postCut(client, srv.URL, c.path, c.body)
		assert.ErrorContains(t, err, "stream error")
		assert.Equal(t, start, got)
		close(broken)
		rest, err := io.ReadAll(other.Body)
		assert.NoError(t, err)
		assert.Contains(t, string(rest), "one two ")
		assert.True(t, sameConn, "both streams were on one connection")
	})
	t.Run("a writer that hides the server's", func(t *testing.T) {
		got, err := serve(t, func(next http.Handler) http.Handler {
			hidden := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(opaqueWriter{w}, r) })
			router := gin.New()
			router.Use(middleware.Recovery())
			router.Any("/llm/*path", gin.WrapH(hidden))
			return router
		}, overTLS)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, start, got)
	})
}

// On /ai/ the client learns of the failure too: before the first frame with an
// HTTP error, or an answer of the fallback, and after it with an error frame.
func TestBrokenStream_Translated(t *testing.T) {
	t.Parallel()
	c := brokenCallNamed(t, "openai parallel")
	const path = "/ai/primary/v1/chat/completions"
	t.Run("nothing sent", func(t *testing.T) {
		t.Parallel()
		h := brokenHarness(t, c, "")
		resp, got, err := h.postCut(http.DefaultClient, "", path, failoverStreamBody)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode, got)
	})
	t.Run("nothing sent, with a fallback", func(t *testing.T) {
		t.Parallel()
		h := newFailoverHarness(t, brokenStream(c.contentType, nil), serveOpenAIText("from the fallback"), nil)
		resp, got, err := h.postCut(http.DefaultClient, "", path, failoverStreamBody)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Contains(t, got, " fallback")
	})
	t.Run("after text", func(t *testing.T) {
		t.Parallel()
		h := brokenHarness(t, c, c.whole[:c.first])
		_, got, err := h.postCut(http.DefaultClient, "", path, failoverStreamBody)
		require.NoError(t, err)
		assert.Contains(t, got, "Sure.")
		assert.Contains(t, got, `"error"`)
	})
}

// The Bedrock bridges tell the client too, though the AWS SDK reports no error
// for a connection that breaks.
func TestBrokenStream_BedrockBridges(t *testing.T) {
	t.Parallel()
	whole := string(bedrockStream(t, "Sure.", `{"to":"x"}`))
	ends := frameEnds(t, whole)
	for _, b := range bedrockBridges {
		if !b.stream {
			continue
		}
		for name, c := range map[string]struct {
			end    int
			broken bool
		}{
			"nothing sent":   {0, true},
			"between events": {ends[1], true},
			"in an event":    {(ends[3] + ends[4]) / 2, true},
			"after the end":  {len(whole), false},
		} {
			for _, filtered := range []bool{false, true} {
				t.Run(b.name+"/"+name+"/filtered="+strconv.FormatBool(filtered), func(t *testing.T) {
					t.Parallel()
					var filters []*models.Filter
					if filtered {
						filters = append(filters, forbiddenResponseGuardrail())
					}
					h, v := converseHarness(t, false, filters...)
					v.broken = brokenStream("application/vnd.amazon.eventstream", []byte(whole[:c.end]))
					resp, body := b.post(h)
					got := string(body)
					if c.end == 0 && !b.anthropic {
						// /ai/ and /v1 have sent nothing: the status says it.
						assert.Equal(t, http.StatusBadGateway, resp.StatusCode, got)
						assert.Contains(t, got, `"error":{`)
						return
					}
					assert.Equal(t, http.StatusOK, resp.StatusCode, got)
					assert.Equal(t, c.end > 0, strings.Contains(got, "Sure."), got)
					if !c.broken {
						assert.NotContains(t, got, "error")
						assert.True(t, strings.Contains(got, "message_stop") || strings.Contains(got, `"finish_reason":"`), got)
						return
					}
					assert.Contains(t, got, "the Bedrock stream failed before it completed")
					assert.NotContains(t, got, "message_stop")
					assert.NotContains(t, got, `"finish_reason":"`)
				})
			}
		}
	}
}

// abortStream reaches the server's connection through every writer the
// gateway puts around it, so the handler returns and nothing panics.
func TestAbortStream_ThroughEveryWriter(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(http.ResponseWriter) http.ResponseWriter{
		"none": func(w http.ResponseWriter) http.ResponseWriter { return w },
		"server timing": func(w http.ResponseWriter) http.ResponseWriter {
			return &timingWriter{ResponseWriter: w, rt: &requestTiming{}}
		},
		"agent trace": func(w http.ResponseWriter) http.ResponseWriter { return &captureStatusWriter{ResponseWriter: w} },
		"status":      func(w http.ResponseWriter) http.ResponseWriter { return &statusWriter{ResponseWriter: w} },
		"rate limit":  func(w http.ResponseWriter) http.ResponseWriter { return &rateLimitHeaderWriter{ResponseWriter: w} },
		"body limit": func(w http.ResponseWriter) http.ResponseWriter {
			return &cappedBodyWriter{ResponseWriter: w, body: &cappedBody{}}
		},
		"stream landmarks": func(w http.ResponseWriter) http.ResponseWriter {
			return newCallerMarkWriter(w, newStreamTiming(time.Now()), "text/event-stream", "openai")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			returned := make(chan bool, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				done := false
				defer func() { returned <- done }()
				w = wrap(w)
				_, _ = w.Write([]byte("half"))
				w.(http.Flusher).Flush()
				abortStream(w, r)
				done = true
			}))
			defer srv.Close()
			resp, err := http.Get(srv.URL)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.Equal(t, "half", string(body))
			assert.True(t, <-returned, "the handler panicked")
		})
	}
}

// Where the write deadline cannot be set, the handler panics only under a
// net/http server, which recovers it; another caller may not.
func TestAbortStream_WithoutADeadline(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	assert.NotPanics(t, func() { abortStream(httptest.NewRecorder(), r) })
	r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, &http.Server{}))
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() { abortStream(httptest.NewRecorder(), r) })
}

// Studio's own gateway server with all of its writers in the chain, on the
// wire: what was sent arrives, the end of the body does not, and the server
// goes on serving.
func TestBrokenStream_StudioServer(t *testing.T) {
	spans := withSpanRecorder(t)
	c := brokenCallNamed(t, "openai parallel")
	start := c.whole[:c.first]
	h := brokenHarness(t, c, start, streamCallGuardrail(true))
	h.proxy.config.ServerTiming = true
	rl := newTestLimiter(t, true, nil)
	rl.set(h.primary.ID, rlRule("all", ratelimit.LimitRequests, 9))
	h.proxy.SetRateLimiter(rl)
	srv := h.proxy.newServer(serveWithRecorder(h.proxy.Handler(), h.recorder))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	for range 2 {
		conn, err := net.Dial("tcp", ln.Addr().String())
		require.NoError(t, err)
		_, err = fmt.Fprintf(conn, "POST /llm/call/primary/v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", h.apiKey, len(c.body), c.body)
		require.NoError(t, err)
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		wire, err := io.ReadAll(conn)
		require.NoError(t, err, "the gateway closes the connection")
		_ = conn.Close()
		assert.True(t, strings.HasPrefix(string(wire), "HTTP/1.1 200 OK\r\n"), string(wire))
		assert.Contains(t, string(wire), "Sure.")
		assert.NotContains(t, string(wire), "\r\n0\r\n")
		for _, header := range []string{"Transfer-Encoding: chunked", "Server-Timing:", "X-Ratelimit-Limit: 9"} {
			assert.Contains(t, string(wire), header)
		}
	}
	require.Eventually(t, func() bool { return len(h.proxyLogs()) == 2 }, 10*time.Second, 20*time.Millisecond)
	h.proxy.waitForAnalyzers()
	assert.NotEmpty(t, spans.Ended())
	for _, l := range h.proxyLogs() {
		assert.Equal(t, http.StatusBadGateway, l.ResponseCode)
	}
}
