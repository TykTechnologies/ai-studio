package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// setTriggers changes when the primary fails over.
func (h *failoverHarness) setTriggers(triggers models.LLMFailoverTriggers) {
	h.t.Helper()
	h.primary.Failover.Triggers = &triggers
	require.NoError(h.t, h.db.Save(h.primary).Error)
	require.NoError(h.t, h.proxy.loadResources())
}

// failoverVendors are OpenAI, whose driver streams, and Bedrock, whose stream
// the bridge pumps itself.
func failoverVendors(t *testing.T) []cutOffVendor {
	return []cutOffVendor{cutOffVendorOf(t, models.OPENAI), cutOffVendorOf(t, models.BEDROCK)}
}

// after waits before it answers as next does.
func after(d time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(d):
			next(w, r)
		}
	}
}

// A streamed attempt that brings no output within its timeout is given up for
// the next one. One that has begun is not cut off by it.
func TestStreamAttempt_Timeout(t *testing.T) {
	t.Parallel()
	for _, v := range failoverVendors(t) {
		for name, tc := range map[string]struct {
			serve    http.HandlerFunc
			want     string
			fallback bool
		}{
			"no headers":    {vendorIdles, "from the fallback", true},
			"no first byte": {v.serve(false, vendorIdles), "from the fallback", true},
			"output goes on past it": {v.serve(true, func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(1500 * time.Millisecond)
				_, _ = io.WriteString(w, v.text)
				v.stops(t, w)
			}), "hellohello", false},
		} {
			t.Run(v.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := v.harness(t, tc.serve, true)
				h.setTriggers(models.LLMFailoverTriggers{AttemptTimeoutSecond: 1})
				start := time.Now()
				resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				text, _ := streamedText(t, body)
				assert.Equal(t, tc.want, text)
				assert.Contains(t, string(body), `"finish_reason":"stop"`)
				assert.NotContains(t, string(body), `"error"`)
				assert.Less(t, time.Since(start), 10*time.Second)
				if !tc.fallback {
					assert.Empty(t, h.fallbackVendor.calls())
					assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
					return
				}
				assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
				var codes []int
				for _, log := range waitForLogs(t, h, 2) {
					codes = append(codes, log.ResponseCode)
				}
				assert.ElementsMatch(t, []int{http.StatusGatewayTimeout, http.StatusOK}, codes)
			})
		}
	}
}

// Without a timeout of its own, a streamed attempt has the idle limit, not the
// limit of non-streamed calls: a vendor may take longer than that to begin.
func TestStreamAttempt_NoTimeoutConfigured(t *testing.T) {
	t.Parallel()
	for _, v := range failoverVendors(t) {
		for name, tc := range map[string]struct {
			serve http.HandlerFunc
			want  string
		}{
			"slow to begin": {after(700*time.Millisecond, v.serve(true, func(w http.ResponseWriter, _ *http.Request) { v.stops(t, w) })), "hello"},
			"silent":        {vendorIdles, "from the fallback"},
		} {
			t.Run(v.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := v.harness(t, tc.serve, true)
				h.proxy.config.LLMTimeout, h.proxy.config.StreamIdleTimeout = 200*time.Millisecond, 2*time.Second
				resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				text, _ := streamedText(t, body)
				assert.Equal(t, tc.want, text)
			})
		}
	}
}

// The duration limit is for the request, not for each attempt.
func TestStreamAttempt_DurationLimitIsShared(t *testing.T) {
	t.Parallel()
	const longest = 2 * time.Second
	for _, v := range failoverVendors(t) {
		for name, timeout := range map[string]int{"passes in the second attempt": 1, "passes in the first": 0} {
			t.Run(v.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := v.harness(t, vendorIdles, true)
				if timeout > 0 { // the fallback is reached, and does not end
					openAI := cutOffVendorOf(t, models.OPENAI)
					h.fallbackVendor.server.Config.Handler = openAI.serve(true, openAI.neverEnds)
				}
				h.setTriggers(models.LLMFailoverTriggers{AttemptTimeoutSecond: timeout})
				h.proxy.config.StreamMaxDuration = longest
				start := time.Now()
				resp, got, err := h.postCut(http.DefaultClient, "", "/ai/primary/v1/chat/completions", failoverStreamBody)
				took := time.Since(start)
				assertFailedBridge(t, err, got)
				assert.GreaterOrEqual(t, took, longest)
				assert.Less(t, took, longest+900*time.Millisecond, "a second attempt with a limit of its own ends a second later")
				if timeout == 0 {
					assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
					assert.Empty(t, h.fallbackVendor.calls(), "no time was left for it")
					return
				}
				assert.Contains(t, got, "hello")
				for _, log := range waitForLogs(t, h, 2) {
					assert.Equal(t, http.StatusGatewayTimeout, log.ResponseCode)
				}
			})
		}
	}
}

// A buffered call of a bridge has the limit of non-streamed calls.
func TestStreamAttempt_BufferedBridges(t *testing.T) {
	t.Parallel()
	const limit = time.Second
	for _, route := range endRoutes() {
		if route.native {
			continue
		}
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			h := route.harness(t, func(cutOffVendor) http.HandlerFunc { return vendorIdles })
			c := h.proxy.config
			c.LLMTimeout, c.StreamIdleTimeout, c.StreamMaxDuration = limit, 100*time.Millisecond, 200*time.Millisecond
			route.body = strings.Replace(route.body, `"stream":true,`, "", 1)
			start := time.Now()
			resp, got, err := route.post(h)
			assertFailedBridge(t, err, got)
			assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode, got)
			assert.GreaterOrEqual(t, time.Since(start), limit)
			assert.Equal(t, http.StatusGatewayTimeout, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}

func TestStreamAttempt_Context(t *testing.T) {
	t.Parallel()
	p := &Proxy{config: &Config{}}
	overall := p.newOuterStream(context.Background())
	defer overall.cancel()

	late := overall.attempt(time.Millisecond)
	<-late.Done()
	assert.ErrorIs(t, late.Err(), context.DeadlineExceeded)
	assert.False(t, late.beginOutput(), "the next attempt may answer")
	assert.False(t, overall.over())

	begun := overall.attempt(50 * time.Millisecond)
	assert.True(t, begun.beginOutput())
	time.Sleep(100 * time.Millisecond)
	assert.NoError(t, begun.Err())
	assert.True(t, begun.beginOutput())
	begun.cancel()
	assert.ErrorIs(t, begun.Err(), context.Canceled)

	left := overall.attempt(time.Hour)
	overall.cancel()
	assert.ErrorIs(t, left.Err(), context.Canceled, "the client left")
	assert.True(t, overall.over())
}
