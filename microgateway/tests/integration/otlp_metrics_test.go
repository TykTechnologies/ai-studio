// tests/integration/otlp_metrics_test.go
//
// Verifies OTLP metrics push from an assembled gateway: with ENABLE_METRICS
// false and the OTEL_* metrics endpoint set, the gateway pushes its metrics,
// with the edge's resource, and serves no /metrics.
package integration

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/stretchr/testify/require"
	colmetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestOTLPMetricsPushWithoutPrometheus(t *testing.T) {
	var mu sync.Mutex
	var pushes []*colmetricpb.ExportMetricsServiceRequest
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m colmetricpb.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &m); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		pushes = append(pushes, &m)
		mu.Unlock()
	}))
	t.Cleanup(collector.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", collector.URL+"/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "100")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"gpt-4","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	baseURL := setupStreamingMetricsTest(t, upstream.URL, func(c *config.Config) {
		c.Observability.EnableMetrics = false
		c.HubSpoke.EdgeID = "edge-otlp"
	})

	status, _ := gatewayGet(t, baseURL+"/metrics", "")
	require.Equal(t, http.StatusNotFound, status, "/metrics is served with ENABLE_METRICS=false")

	status, body := gatewayPost(t, baseURL+"/llm/rest/sse-model/v1/chat/completions", streamingTestToken,
		`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
	require.Equal(t, http.StatusOK, status, string(body))

	// The request's metrics arrive at the collector, with the edge's resource.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range pushes {
			for _, rm := range p.ResourceMetrics {
				res := map[string]string{}
				for _, kv := range rm.Resource.Attributes {
					res[kv.Key] = kv.Value.GetStringValue()
				}
				if res["tyk.plane"] != "edge" || res["service.name"] != "tyk-microgateway" || res["service.instance.id"] != "edge-otlp" {
					continue
				}
				for _, sm := range rm.ScopeMetrics {
					for _, m := range sm.Metrics {
						if strings.HasPrefix(m.Name, "gen_ai.server.request.duration") {
							return true
						}
					}
				}
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond, "the request's metrics were never pushed with the edge's resource")
}
