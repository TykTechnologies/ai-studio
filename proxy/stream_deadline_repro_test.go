package proxy

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The test of GitHub #1662, with short limits: a stream that the limit cuts
// off while the vendor is still sending ends with an error event, never with
// a normal stop.
func TestStreamDeadlineRepro(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		limit, duration time.Duration
		timesOut        bool
	}{
		{"short", 500 * time.Millisecond, time.Minute, true},
		{"long", 30 * time.Second, 500 * time.Millisecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var finished atomic.Bool
			serve := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for deadline := time.Now().Add(c.duration); time.Now().Before(deadline); {
					fmt.Fprintf(w, "data: %s\n\n", openAIChunk("hello", nil))
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
						return
					case <-time.After(50 * time.Millisecond):
					}
				}
				finished.Store(true)
				stop := "stop"
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", openAIChunk("", &stop))
			}
			h := newFailoverHarness(t, serve, serveOpenAIText("unused"), noFailover)
			h.proxy.config.LLMTimeout = c.limit
			start := time.Now()
			resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
			got := string(body)
			assert.Equal(t, !c.timesOut, finished.Load(), "the vendor finished")
			if c.timesOut {
				assert.GreaterOrEqual(t, time.Since(start), c.limit-100*time.Millisecond)
				assertNotComplete(t, resp.StatusCode, got)
				return
			}
			assert.Equal(t, http.StatusOK, resp.StatusCode, got)
			assert.Contains(t, got, `"finish_reason":"stop"`)
			assert.Contains(t, got, "[DONE]")
			assert.NotContains(t, got, `"error"`)
			assert.Equal(t, http.StatusOK, waitForLogs(t, h, 1)[0].ResponseCode)
		})
	}
}
