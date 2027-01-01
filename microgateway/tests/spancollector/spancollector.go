// Package spancollector is an OpenTelemetry collector for tests: it takes the
// spans that a gateway exports over OTLP.
package spancollector

import (
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	colpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// Collector has the spans exported so far.
type Collector struct {
	mu    sync.Mutex
	spans []*tracepb.Span
}

// Start starts a collector and has gateways that start from now on export to it.
func Start(t *testing.T) *Collector {
	t.Helper()
	c := &Collector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req colpb.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				c.spans = append(c.spans, ss.Spans...)
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", srv.URL+"/v1/traces")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "50")
	return c
}

// Trace returns the spans of a trace (hex) that came so far.
func (c *Collector) Trace(id string) []*tracepb.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*tracepb.Span
	for _, s := range c.spans {
		if hex.EncodeToString(s.TraceId) == id {
			out = append(out, s)
		}
	}
	return out
}

// Calls waits for n spans of a trace that have the attribute gen_ai.operation.name,
// one for each hop of a call, and returns them.
func (c *Collector) Calls(t *testing.T, id string, n int) []*tracepb.Span {
	t.Helper()
	var calls []*tracepb.Span
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		calls = nil
		for _, s := range c.Trace(id) {
			if s.Kind == tracepb.Span_SPAN_KIND_SERVER && Attributes(s)["gen_ai.operation.name"] != "" {
				calls = append(calls, s)
			}
		}
		if len(calls) >= n {
			break
		}
	}
	if len(calls) != n {
		t.Fatalf("trace %s: %d exported spans of a call, want %d", id, len(calls), n)
	}
	return calls
}

// Attributes are the string attributes of a span.
func Attributes(s *tracepb.Span) map[string]string {
	out := map[string]string{}
	for _, kv := range s.Attributes {
		out[kv.Key] = kv.Value.GetStringValue()
	}
	return out
}
