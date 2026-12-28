// tests/integration/log_correlation_test.go
//
// Verifies the edge's request-path log lines carry the request's trace
// (trace_id, span_id) through an assembled gateway: a line logged from inside
// the proxy hop (the response-hook adapter, called for every buffered
// response) carries the caller's trace, and a request with no trace logs no
// trace fields at all.
package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

// testLogs is what the global logger writes to in this package. The logger is
// built here, before any test runs, as the microgateway's setupEarlyLogging
// builds it (with the trace hook), and never replaced: goroutines of an earlier
// test's gateway (a stream's completion hooks) may log at any time, and would
// race with a test that swaps it. A test that reads the log points testLogs at
// its own buffer instead.
var testLogs = func() *logSink {
	s := &logSink{}
	log.Logger = zerolog.New(s).With().Timestamp().Logger().Hook(logger.TraceHook)
	return s
}()

// logSink writes to the writer a test has set, or to stderr.
type logSink struct {
	mu sync.Mutex
	to io.Writer
}

func (s *logSink) set(w io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.to = w
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.to == nil {
		return os.Stderr.Write(p)
	}
	return s.to.Write(p)
}

// syncBuffer is a log sink the gateway's goroutines may write to while the
// test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// take returns the lines logged so far and empties the buffer.
func (b *syncBuffer) take(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		lines = append(lines, m)
	}
	b.buf.Reset()
	return lines
}

func TestEdgeLogLinesCarryTheRequestTrace(t *testing.T) {
	// At debug level. Registered before the gateway so that both are restored
	// only after the gateway has shut down.
	logged := &syncBuffer{}
	prevLevel := zerolog.GlobalLevel()
	t.Cleanup(func() {
		testLogs.set(nil)
		zerolog.SetGlobalLevel(prevLevel)
	})
	testLogs.set(logged)
	zerolog.SetGlobalLevel(zerolog.DebugLevel)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"gpt-4","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	baseURL := setupStreamingMetricsTest(t, upstream.URL)

	post := func(traceparent string) []map[string]any {
		t.Helper()
		logged.take(t) // drop start-up lines and earlier requests
		// A stream: an answer read whole runs the hooks only for an LLM that has plugins.
		req, err := http.NewRequest(http.MethodPost, baseURL+"/llm/stream/sse-model/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+streamingTestToken)
		if traceparent != "" {
			req.Header.Set("traceparent", traceparent)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return logged.take(t)
	}
	hookLine := func(lines []map[string]any) map[string]any {
		for _, m := range lines {
			if m["message"] == "OnBeforeWriteHeaders called via adapter" {
				return m
			}
		}
		t.Fatalf("no response-hook line logged inside the hop: %v", lines)
		return nil
	}

	// The untraced request goes first, so no line a traced request's analytics
	// logs late can land among its lines.
	t.Run("untraced request", func(t *testing.T) {
		lines := post("")
		hookLine(lines)
		for _, m := range lines {
			require.NotContains(t, m, logger.FieldTraceID, "line %v", m)
			require.NotContains(t, m, logger.FieldSpanID, "line %v", m)
		}
	})

	t.Run("traced request", func(t *testing.T) {
		// Export is off on this gateway, so the hop's span context is the
		// caller's: its trace ID and parent span ID.
		const traceID, spanID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
		m := hookLine(post("00-" + traceID + "-" + spanID + "-01"))
		require.Equal(t, traceID, m[logger.FieldTraceID], "line %v", m)
		require.Equal(t, spanID, m[logger.FieldSpanID], "line %v", m)
	})
}
