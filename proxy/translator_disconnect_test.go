package proxy

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A client that leaves an /ai/ or /v1 call cancels the inner /llm/ hop, so the
// vendor request ends (and the inner hop's deferred work, a rate-limit slot
// release included, runs) at once rather than when the vendor finishes or
// llmTimeout expires. No failover rung is started for the departed client,
// and the inner hop records the disconnect as a direct /llm/ client's, not as
// the outer deadline (TestUpstreamTimeout_OnTheLoopbackIsRecordedAs504).
func TestTranslator_ClientDisconnectCancelsTheLoopbackHop(t *testing.T) {
	const v1Chat = `{"model":"primary/gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	const v1Stream = `{"model":"primary/gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		name, path, body string
		stream           bool
	}{
		{"ai stream", "/ai/primary/v1/chat/completions", failoverStreamBody, true},
		{"v1 stream", "/v1/chat/completions", v1Stream, true},
		{"ai buffered", "/ai/primary/v1/chat/completions", failoverChatBody, false},
		{"v1 buffered", "/v1/chat/completions", v1Chat, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived := make(chan struct{}, 1)
			vendorGone := make(chan struct{})
			release := make(chan struct{})
			// The primary answers a stream with one chunk, a buffered call
			// with nothing, then holds the request open until it is cancelled.
			vendor := func(w http.ResponseWriter, r *http.Request) {
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\n", openAIChunk("partial", nil))
					w.(http.Flusher).Flush()
				}
				arrived <- struct{}{}
				select {
				case <-r.Context().Done():
					close(vendorGone)
				case <-release:
				}
			}
			// The waterfall stays on: a cancelled attempt must not move on to
			// the fallback.
			h := newFailoverHarness(t, vendor, serveOpenAIText("never"), nil)
			t.Cleanup(func() { close(release) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+tc.path, strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")

			done := make(chan struct{})
			go func() {
				defer close(done)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return // the buffered call is cancelled before any response
				}
				defer resp.Body.Close()
				line, err := bufio.NewReader(resp.Body).ReadString('\n')
				assert.NoError(t, err)
				assert.Contains(t, line, "partial")
				cancel()
			}()

			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("the vendor never received the request")
			}
			if !tc.stream {
				cancel()
			}
			<-done

			select {
			case <-vendorGone:
			case <-time.After(3 * time.Second):
				t.Fatal("the vendor request was not cancelled after the client left")
			}
			assert.Never(t, func() bool { return len(h.fallbackVendor.calls()) > 0 }, 300*time.Millisecond, 20*time.Millisecond,
				"no failover rung is started for a client that left")

			// The inner hop's row reads as a client that left /llm/ directly,
			// not as the outer attempt's deadline (504): 502 when no answer
			// had arrived, the stream's 200 once it had started.
			want := http.StatusBadGateway
			if tc.stream {
				want = http.StatusOK
			}
			waitForProxyLog(t, h.db, h.app.ID, want)
			h.proxy.waitForAnalyzers()
			var logs []models.ProxyLog
			require.NoError(t, h.db.Where("app_id = ?", h.app.ID).Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, want, logs[0].ResponseCode)
		})
	}
}
