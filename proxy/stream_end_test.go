package proxy

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream/eventstreamapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// endRoute is a way to ask for a stream: a native route, or a bridge over the
// loopback hop.
type endRoute struct {
	name, path, body string
	vendor           models.Vendor
	native           bool
	auth             func(h *failoverHarness) []string
}

func endRoutes() []endRoute {
	bearer := func(*failoverHarness) []string { return nil }
	return []endRoute{
		{"native openai", "/llm/stream/primary/v1/chat/completions", failoverStreamBody, models.OPENAI, true, bearer},
		{"llm/call openai", "/llm/call/primary/v1/chat/completions", failoverStreamBody, models.OPENAI, true, bearer},
		{"native bedrock", "/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, models.BEDROCK, true,
			func(h *failoverHarness) []string {
				return []string{"Authorization", "AWS4-HMAC-SHA256 Credential=" + h.apiKey + "/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x"}
			}},
		{"ai openai", "/ai/primary/v1/chat/completions", failoverStreamBody, models.OPENAI, false, bearer},
		{"ai bedrock", "/ai/primary/v1/chat/completions", failoverStreamBody, models.BEDROCK, false, bearer},
		{"v1 openai", "/v1/chat/completions", strings.Replace(failoverStreamBody, `"gpt-4o"`, `"primary/gpt-4o"`, 1), models.OPENAI, false, bearer},
		{"v1 bedrock", "/v1/chat/completions", strings.Replace(failoverStreamBody, `"gpt-4o"`, `"primary/gpt-4o"`, 1), models.BEDROCK, false, bearer},
		{"anthropic bedrock", "/anthropic/primary/v1/messages", `{"model":"claude","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`, models.BEDROCK, false,
			func(h *failoverHarness) []string { return []string{"x-api-key", h.apiKey} }},
	}
}

// endRoutesOf are the ones with the names.
func endRoutesOf(t *testing.T, names ...string) []endRoute {
	t.Helper()
	var routes []endRoute
	for _, name := range names {
		i := slices.IndexFunc(endRoutes(), func(e endRoute) bool { return e.name == name })
		require.GreaterOrEqual(t, i, 0, name)
		routes = append(routes, endRoutes()[i])
	}
	return routes
}

func (e endRoute) harness(t *testing.T, serve func(cutOffVendor) http.HandlerFunc) *failoverHarness {
	v := cutOffVendorOf(t, e.vendor)
	h := v.harness(t, serve(v), false)
	if e.vendor == models.BEDROCK {
		h.primary.DefaultModel = "anthropic.claude-3"
		require.NoError(t, h.db.Save(h.primary).Error)
		require.NoError(t, h.proxy.loadResources())
	}
	return h
}

func (e endRoute) post(h *failoverHarness) (*http.Response, string, error) {
	return h.postCut(http.DefaultClient, "", e.path, e.body, e.auth(h)...)
}

// assertFailedBridge checks what a bridge's client got: an error, and nothing
// that reads as a complete answer.
func assertFailedBridge(t *testing.T, err error, got string) {
	t.Helper()
	assert.NoError(t, err)
	assert.Contains(t, got, `"error":{`)
	assert.NotContains(t, got, "message_stop")
	assert.NotContains(t, got, `"finish_reason":"`)
}

// A gateway limit is logged as 504, whichever hop's limit passes first and
// whether or not the vendor is still sending. A native route's client sees the
// connection break, a bridge's an error.
func TestStreamEnd_LimitIsLoggedAs504(t *testing.T) {
	t.Parallel()
	const limit = 500 * time.Millisecond
	for _, route := range endRoutes() {
		for name, tc := range map[string]struct {
			serve func(cutOffVendor) http.HandlerFunc
			text  bool
		}{
			"active":           {func(v cutOffVendor) http.HandlerFunc { return v.serve(true, v.neverEnds) }, true},
			"idle after text":  {func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorIdles) }, true},
			"idle, no text":    {func(v cutOffVendor) http.HandlerFunc { return v.serve(false, vendorIdles) }, false},
			"no answer at all": {func(cutOffVendor) http.HandlerFunc { return vendorIdles }, false},
		} {
			for _, first := range []string{"both", "inner"} {
				if first == "inner" && route.native {
					continue
				}
				t.Run(route.name+"/"+name+"/"+first, func(t *testing.T) {
					t.Parallel()
					h := route.harness(t, tc.serve)
					if first == "inner" {
						h.innerLimit = limit
					} else {
						h.limit(limit)
					}
					resp, got, err := route.post(h)
					switch {
					case !route.native:
						assertFailedBridge(t, err, got)
						if !tc.text {
							assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode, got)
						}
					case name == "no answer at all":
						assert.NoError(t, err)
						assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode, got)
					default:
						assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					}
					log := waitForLogs(t, h, 1)[0]
					assert.Equal(t, http.StatusGatewayTimeout, log.ResponseCode, log.ResponseBody)
				})
			}
		}
	}
}

// The outer hop's own limit, a failover attempt's, passes first: the inner hop
// only sees its caller hang up, and logs the 504 the client gets.
func TestStreamEnd_OuterLimitFirst(t *testing.T) {
	t.Parallel()
	off := false
	for _, v := range failoverVendors(t) {
		for name, serve := range map[string]http.HandlerFunc{"no first byte": v.serve(false, vendorIdles), "no headers": vendorIdles} {
			t.Run(v.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := v.harness(t, serve, true)
				h.setTriggers(models.LLMFailoverTriggers{AttemptTimeoutSecond: 1, OnTimeout: &off})
				resp, got, err := h.postCut(http.DefaultClient, "", "/ai/primary/v1/chat/completions", failoverStreamBody)
				assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
				assertFailedBridge(t, err, got)
				assert.Equal(t, http.StatusGatewayTimeout, waitForLogs(t, h, 1)[0].ResponseCode)
			})
		}
	}
}

// A client that leaves is no timeout and no vendor failure.
func TestStreamEnd_ClientLeaving(t *testing.T) {
	t.Parallel()
	for _, route := range endRoutes() {
		for _, active := range []bool{true, false} {
			t.Run(route.name+"/active="+strconv.FormatBool(active), func(t *testing.T) {
				t.Parallel()
				h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
					if active {
						return v.serve(true, v.neverEnds)
					}
					return v.serve(true, vendorIdles)
				})
				ctx, leave := context.WithCancel(context.Background())
				defer leave()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+route.path, strings.NewReader(route.body))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				req.Header.Set("Content-Type", "application/json")
				for i, kv := 0, route.auth(h); i+1 < len(kv); i += 2 {
					req.Header.Set(kv[i], kv[i+1])
				}
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				_, err = io.ReadAtLeast(resp.Body, make([]byte, 1), 1)
				require.NoError(t, err)
				leave()
				log := waitForLogs(t, h, 1)[0]
				assert.Equal(t, http.StatusOK, log.ResponseCode, log.ResponseBody)
			})
		}
	}
}

// A vendor that breaks off, or closes cleanly before its end marker, is a 502
// in the log. A bridge's client gets an error for both. A native client gets
// the vendor's bytes: its connection breaks only when the vendor's did.
func TestStreamEnd_VendorCutsTheStream(t *testing.T) {
	t.Parallel()
	for _, route := range endRoutes() {
		for name, end := range map[string]http.HandlerFunc{"breaks off": vendorBreaksOff, "closes early": vendorClosesEarly} {
			for _, withText := range []bool{true, false} {
				t.Run(route.name+"/"+name+"/text="+strconv.FormatBool(withText), func(t *testing.T) {
					t.Parallel()
					h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(withText, end) })
					resp, got, err := route.post(h)
					switch {
					case !route.native:
						assertFailedBridge(t, err, got)
						if !withText {
							assert.Equal(t, http.StatusBadGateway, resp.StatusCode, got)
						}
					case name == "closes early":
						assert.NoError(t, err)
						assert.Equal(t, map[bool]string{true: cutOffVendorOf(t, route.vendor).text}[withText], got)
					default:
						assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					}
					log := waitForLogs(t, h, 1)[0]
					assert.Equal(t, http.StatusBadGateway, log.ResponseCode, log.ResponseBody)
				})
			}
		}
	}
}

// Why a stream ended is on the gateway's span, apart from the status.
func TestStreamEnd_ReasonOnTheSpan(t *testing.T) {
	for _, route := range endRoutesOf(t, "native openai", "native bedrock") {
		for name, tc := range map[string]struct {
			limit time.Duration
			end   http.HandlerFunc
			want  streamEnd
		}{
			"limit":        {500 * time.Millisecond, vendorIdles, streamTooLong},
			"breaks off":   {0, vendorBreaksOff, streamVendorBroke},
			"closes early": {0, vendorClosesEarly, streamVendorBroke},
			"whole": {0, func(w http.ResponseWriter, _ *http.Request) {
				if route.vendor == models.OPENAI {
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				} else {
					_, _ = w.Write(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}))
				}
			}, streamCompleted},
		} {
			t.Run(route.name+"/"+name, func(t *testing.T) {
				rec := withSpanRecorder(t)
				h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, tc.end) })
				h.limit(tc.limit)
				resp, _, _ := route.post(h)
				assert.Equal(t, http.StatusOK, resp.StatusCode)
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

// A caller can't name a hop, and neither the vendor nor a client ever sees the
// header.
func TestStreamEnd_Header(t *testing.T) {
	t.Parallel()
	const key = "forged-stream-end"
	hop := &hopEnd{}
	hopEnds.Store(key, hop)
	t.Cleanup(func() { hopEnds.Delete(key) })
	for _, route := range endRoutes() {
		t.Run(route.name, func(t *testing.T) {
			h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorClosesEarly) })
			resp, _, _ := h.postCut(http.DefaultClient, "", route.path, route.body,
				append([]string{hdrInternalStreamEnd, key, hdrInternalHop, "forged", hdrInternalDeadline, "1"}, route.auth(h)...)...)
			assert.Empty(t, hop.get(), "a caller reached another call's hop")
			for _, headers := range []http.Header{resp.Header, resp.Trailer} {
				for name := range headers {
					assert.False(t, strings.HasPrefix(name, "X-Tyk-Internal"), name)
					assert.NotEqual(t, hdrStreamBlocked, name)
				}
			}
			calls := h.primaryVendor.calls()
			require.NotEmpty(t, calls)
			for _, c := range calls {
				for name := range c.Headers {
					assert.False(t, strings.HasPrefix(name, "X-Tyk-Internal"), name)
				}
			}
			// The forged deadline, long past, does not turn a 502 into a 504.
			assert.Equal(t, http.StatusBadGateway, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

func TestFailedStreamEnd(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	left, leave := context.WithCancel(context.Background())
	leave()
	request := func(ctx context.Context, deadline time.Time, trusted bool) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(ctx)
		r.RemoteAddr = "127.0.0.1:1"
		if !deadline.IsZero() {
			r.Header.Set(hdrInternalDeadline, strconv.FormatInt(deadline.UnixMilli(), 10))
		}
		if trusted {
			r.Header.Set(hdrInternalHop, internalHopToken)
		}
		return r
	}
	past, future := time.Now().Add(-time.Second), time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		r    *http.Request
		err  error
		want streamEnd
	}{
		"a call's limit":             {request(context.Background(), time.Time{}, false), context.DeadlineExceeded, streamTimedOut},
		"the request's limit":        {request(expired, time.Time{}, false), io.ErrUnexpectedEOF, streamTimedOut},
		"the outer hop's limit":      {request(left, past, true), context.Canceled, streamTimedOut},
		"the outer client left":      {request(left, future, true), context.Canceled, streamClientLeft},
		"a client's forged deadline": {request(left, past, false), context.Canceled, streamClientLeft},
		"the client left":            {request(left, time.Time{}, false), context.Canceled, streamClientLeft},
		"the vendor broke":           {request(context.Background(), future, true), io.ErrUnexpectedEOF, streamVendorBroke},
	} {
		assert.Equal(t, tc.want, failedStreamEnd(tc.r, tc.err), name)
	}
}

// hopHeaders are what the outer hop sends with a request whose deadline is at.
func hopHeaders(t *testing.T, at time.Time) []string {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	_, done := setLoopbackStreamEnd(req)
	t.Cleanup(done)
	return []string{hdrInternalHop, internalHopToken, hdrInternalStreamEnd, req.Header.Get(hdrInternalStreamEnd),
		hdrInternalDeadline, strconv.FormatInt(at.UnixMilli(), 10)}
}

// The client leaves, and the outer hop's deadline passes while the last check
// of what it was sent still runs: the client left, nothing timed out.
func TestStreamEnd_DeadlinePassesDuringTheLastCheck(t *testing.T) {
	t.Parallel()
	for _, route := range endRoutesOf(t, "llm/call openai", "native bedrock") {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for attempt := 0; attempt < 10; attempt++ {
				h := route.harness(t, func(v cutOffVendor) http.HandlerFunc { return v.serve(true, vendorIdles) })
				h.primary.Filters = []*models.Filter{networkResponseGuardrail()} // takes 400 ms
				require.NoError(t, h.db.Save(h.primary).Error)
				require.NoError(t, h.proxy.loadResources())
				hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 1)}
				h.proxy.AddResponseHook(hook)
				deadline := time.Now().Add(300 * time.Millisecond)
				h.hangUp(route.path, route.body, "hello", append(hopHeaders(t, deadline), route.auth(h)...)...)
				if time.Until(deadline) < 100*time.Millisecond {
					continue // too slow a start: the deadline may have passed first
				}
				assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
				assert.Equal(t, http.StatusOK, (<-hook.done).StatusCode)
				assert.True(t, time.Now().After(deadline), "the check outlived the deadline")
				return
			}
			t.Fatal("no request got to its first text in time")
		})
	}
}

// The end reason is that of the moment the request was cancelled.
func TestFailedStreamEnd_AfterTheClientLeft(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(ctx)
	r.RemoteAddr = "127.0.0.1:1"
	deadline := time.Now().Add(2 * time.Second)
	for h, i := hopHeaders(t, deadline), 0; i < len(h); i += 2 {
		r.Header.Set(h[i], h[i+1])
	}
	r = withHopEnd(r)
	hop := r.Context().Value(hopEndKey{}).(*hopEnd)
	leave()
	require.Eventually(t, func() bool { return hop.cancelled.Load() != 0 }, time.Second, time.Millisecond)
	time.Sleep(time.Until(deadline.Add(50 * time.Millisecond)))
	assert.Equal(t, streamClientLeft, failedStreamEnd(r, context.Canceled))
	assert.Equal(t, http.StatusBadGateway, loopbackAwareTransportStatus(r, context.Canceled))
}

// A vendor's error text, which no filter has read, does not reach the client
// of /anthropic/.
func TestStreamEnd_VendorErrorTextStaysBack(t *testing.T) {
	t.Parallel()
	var frame bytes.Buffer
	require.NoError(t, eventstream.NewEncoder().Encode(&frame, eventstream.Message{
		Headers: eventstream.Headers{
			{Name: eventstreamapi.MessageTypeHeader, Value: eventstream.StringValue(eventstreamapi.ExceptionMessageType)},
			{Name: eventstreamapi.ExceptionTypeHeader, Value: eventstream.StringValue("internalServerException")},
			{Name: eventstreamapi.ContentTypeHeader, Value: eventstream.StringValue("application/json")},
		},
		Payload: []byte(`{"message":"the vendor's own words"}`),
	}))
	route := endRoutesOf(t, "anthropic bedrock")[0]
	h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
		v.text = frame.String()
		return v.serve(true, vendorClosesEarly)
	})
	resp, got, err := route.post(h)
	assertFailedBridge(t, err, got)
	assert.GreaterOrEqual(t, resp.StatusCode, 500, got)
	assert.Contains(t, got, "the Bedrock stream failed before it completed")
	assert.NotContains(t, got, "own words")
}
