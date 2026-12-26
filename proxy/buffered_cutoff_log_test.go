package proxy

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A buffered vendor answer that breaks off midway, or that a limit cuts off,
// leaves a failed row in the proxy log, and the client's answer is aborted.
func TestNativeBuffered_CutOffAnswerIsLogged(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		limit time.Duration
		end   func(r *http.Request)
		want  int
	}{
		"the vendor breaks off": {0, func(*http.Request) { panic(http.ErrAbortHandler) }, http.StatusBadGateway},
		"the limit passes":      {500 * time.Millisecond, func(r *http.Request) { <-r.Context().Done() }, http.StatusGatewayTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[`))
				w.(http.Flusher).Flush()
				tc.end(r)
			}
			h := newFailoverHarness(t, serve, serveOpenAIText("unused"), noFailover)
			h.proxy.config.LLMTimeout = tc.limit
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary/v1/chat/completions",
				bytes.NewBufferString(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				var body bytes.Buffer
				_, err = body.ReadFrom(resp.Body)
				resp.Body.Close()
			}
			assert.Error(t, err, "the answer must not look complete")
			logs := waitForLogs(t, h, 1)
			require.Len(t, logs, 1, "no proxy log row")
			assert.Equal(t, tc.want, logs[0].ResponseCode)
		})
	}
}

// A client that leaves midway is not logged as a vendor failure.
func TestNativeBuffered_ClientLeavingIsNotLogged(t *testing.T) {
	t.Parallel()
	vendorDone := make(chan struct{})
	h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
		defer close(vendorDone)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}, serveOpenAIText("unused"), noFailover)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary/v1/chat/completions",
		bytes.NewBufferString(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	time.AfterFunc(300*time.Millisecond, leave)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	<-vendorDone
	time.Sleep(300 * time.Millisecond) // nothing to wait for: no row may appear
	h.proxy.waitForAnalyzers()
	assert.Empty(t, h.proxyLogs())
}
