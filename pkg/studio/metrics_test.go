package studio

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	colmetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
)

// Studio standalone: with the OTEL_* metrics endpoint set, Studio pushes its
// metrics with the control plane's resource, also with METRICS_ENABLED=false,
// which then serves no /metrics; Stop's flush sends the last interval.
func TestInitMetricsPushesOverOTLP(t *testing.T) {
	for _, prometheus := range []bool{true, false} {
		t.Run(map[bool]string{true: "with /metrics", false: "push only"}[prometheus], func(t *testing.T) {
			var mu sync.Mutex
			var got []*colmetricpb.ExportMetricsServiceRequest
			rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var m colmetricpb.ExportMetricsServiceRequest
				if err := proto.Unmarshal(body, &m); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				got = append(got, &m)
				mu.Unlock()
			}))
			t.Cleanup(rcv.Close)
			t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", rcv.URL+"/v1/metrics")
			t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
			t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "3600000")
			t.Cleanup(func() { metrics.Init() })

			shutdown := initMetrics(context.Background(), &config.AppConf{MetricsEnabled: prometheus, MetricsPath: "/metrics"},
				otelsetup.Identity{Version: "1.2.3", InstanceID: "node-x", Edition: otelsetup.EditionCE, Plane: otelsetup.PlaneControl}, nil)
			if shutdown == nil {
				t.Fatal("no flush returned with push on")
			}
			if (metrics.Handler() != nil) != prometheus {
				t.Errorf("/metrics handler present = %v, want %v", metrics.Handler() != nil, prometheus)
			}
			metrics.RecordRequest(context.Background(), "app", "openai", "gpt-4o", 200)
			if err := shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(got) == 0 {
				t.Fatal("nothing pushed")
			}
			var plane, pushed string
			for _, rm := range got[len(got)-1].ResourceMetrics {
				for _, kv := range rm.Resource.Attributes {
					if kv.Key == "tyk.plane" {
						plane = kv.Value.GetStringValue()
					}
				}
				for _, sm := range rm.ScopeMetrics {
					for _, m := range sm.Metrics {
						if m.Name == "aistudio_llm_requests_total" {
							pushed = m.Name
						}
					}
				}
			}
			if plane != otelsetup.PlaneControl || pushed == "" {
				t.Errorf("pushed plane %q, aistudio_llm_requests_total pushed %v", plane, pushed != "")
			}
		})
	}
}

// Without the OTEL_* endpoint nothing is pushed and there is nothing to
// flush; METRICS_ENABLED=false then sets up no metrics at all.
func TestInitMetricsWithoutOTLP(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
	t.Cleanup(func() { metrics.Init() })
	if s := initMetrics(context.Background(), &config.AppConf{MetricsEnabled: true}, otelsetup.Identity{}, nil); s != nil {
		t.Error("a flush returned without push")
	}
	if metrics.Handler() == nil {
		t.Error("/metrics not set up with METRICS_ENABLED")
	}
}
