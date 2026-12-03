package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	colmetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
)

// otlpReceiver is an OTLP/HTTP metrics endpoint that keeps what it receives.
type otlpReceiver struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []*colmetricpb.ExportMetricsServiceRequest
}

func newOTLPReceiver(t *testing.T) *otlpReceiver {
	t.Helper()
	r := &otlpReceiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var m colmetricpb.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &m); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.reqs = append(r.reqs, &m)
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(nil)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// last returns the last export's metrics by name, and its resource
// attributes.
func (r *otlpReceiver) last(t *testing.T) (map[string]*metricpb.Metric, map[string]string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) == 0 {
		t.Fatal("the OTLP receiver got nothing")
	}
	byName := map[string]*metricpb.Metric{}
	res := map[string]string{}
	for _, rm := range r.reqs[len(r.reqs)-1].ResourceMetrics {
		for _, kv := range rm.Resource.Attributes {
			res[kv.Key] = kv.Value.GetStringValue()
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				byName[m.Name] = m
			}
		}
	}
	return byName, res
}

func attrMap(kvs []*commonpb.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		switch v := kv.Value.Value.(type) {
		case *commonpb.AnyValue_StringValue:
			m[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			m[kv.Key] = strconv.FormatInt(v.IntValue, 10)
		}
	}
	return m
}

// otlpEnv points the OTLP metrics exporter at r over HTTP, with an interval
// long enough that only the Shutdown flush exports.
func otlpEnv(t *testing.T, r *otlpReceiver) {
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", r.srv.URL+"/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "3600000")
}

var testIdentity = otelsetup.Identity{
	Version: "9.9.9", InstanceID: "node-1", Edition: otelsetup.EditionCE, Plane: otelsetup.PlaneControl,
}

// With OTLP push on, every core instrument the workload touches arrives at
// the collector with its type and attributes, the push reports the values
// /metrics serves, the resource is the node's, and Shutdown flushes the last
// interval (the interval here is an hour, so the flush is the only export).
func TestOTLPPushCarriesEveryInstrument(t *testing.T) {
	rcv := newOTLPReceiver(t)
	otlpEnv(t, rcv)
	SetLegacyNames(true)
	t.Cleanup(func() { legacyNamesSetting.Store(nil) })
	SetDatabaseState(func() (bool, int64) { return true, 2 })
	t.Cleanup(func() { SetDatabaseState(nil) })

	otlp, err := OTLPOptions(context.Background(), testIdentity)
	if err != nil || len(otlp) == 0 {
		t.Fatalf("OTLPOptions = %d options, %v; want push on", len(otlp), err)
	}
	pulled := sdkmetric.NewManualReader()
	h, shutdown, err := InitE(append(otlp, WithReader(pulled))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Init() })

	recordEverything(context.Background())
	scraped := scrape(t, h)
	var want metricdata.ResourceMetrics
	if err := pulled.Collect(context.Background(), &want); err != nil {
		t.Fatal(err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	got, res := rcv.last(t)

	// Every instrument with data reaches the collector.
	for _, sm := range want.ScopeMetrics {
		for _, m := range sm.Metrics {
			if got[m.Name] == nil {
				t.Errorf("%s was recorded but not pushed", m.Name)
			}
		}
	}
	for _, name := range []string{
		"aistudio_llm_requests_total", "aistudio_llm_tokens_total", // legacy name
		"gen_ai.server.request.duration", "gen_ai.client.token.usage",
		"aistudio_native_requests_total", "aistudio_db_write_retries_total",
		"aistudio_db_writable", "tyk_tracing_capture_dropped", "tyk_agent_cost",
	} {
		if got[name] == nil {
			t.Errorf("%s not pushed", name)
		}
	}

	// Types.
	if s := got["aistudio_llm_requests_total"].GetSum(); s == nil || !s.IsMonotonic {
		t.Errorf("aistudio_llm_requests_total is not a monotonic sum: %v", got["aistudio_llm_requests_total"])
	}
	if s := got["aistudio_llm_inflight_requests"].GetSum(); s == nil || s.IsMonotonic {
		t.Errorf("aistudio_llm_inflight_requests is not an up-down sum: %v", got["aistudio_llm_inflight_requests"])
	}
	if got["gen_ai.server.request.duration"].GetHistogram() == nil {
		t.Error("gen_ai.server.request.duration is not a histogram")
	}
	if got["aistudio_db_writable"].GetGauge() == nil {
		t.Error("aistudio_db_writable is not a gauge")
	}

	// Attributes and values agree with /metrics.
	dp := got["aistudio_llm_requests_total"].GetSum().GetDataPoints()
	if len(dp) != 1 {
		t.Fatalf("aistudio_llm_requests_total points = %d", len(dp))
	}
	attrs := attrMap(dp[0].Attributes)
	if attrs["app_id"] != "app1" || attrs["vendor"] != "openai" || attrs["model"] != "gpt-4" || attrs["status_code"] != "200" {
		t.Errorf("aistudio_llm_requests_total attributes = %v", attrs)
	}
	for _, c := range []struct {
		name   string
		pushed int64
		series *regexp.Regexp
	}{
		{"aistudio_llm_requests_total", dp[0].GetAsInt(), regexp.MustCompile(`(?m)^aistudio_llm_requests_total\{[^}]*\} (\d+)$`)},
		{"aistudio_llm_tokens_total", got["aistudio_llm_tokens_total"].GetSum().GetDataPoints()[0].GetAsInt(), regexp.MustCompile(`(?m)^aistudio_llm_tokens_total\{[^}]*\} (\d+)$`)},
		{"aistudio_native_results_bytes_total", got["aistudio_native_results_bytes_total"].GetSum().GetDataPoints()[0].GetAsInt(), regexp.MustCompile(`(?m)^aistudio_native_results_bytes_total\{[^}]*\} (\d+)$`)},
	} {
		m := c.series.FindStringSubmatch(scraped)
		if m == nil {
			t.Errorf("%s not on /metrics", c.name)
			continue
		}
		if m[1] != strconv.FormatInt(c.pushed, 10) {
			t.Errorf("%s: /metrics says %s, push says %d", c.name, m[1], c.pushed)
		}
	}

	// The node's resource.
	for k, v := range map[string]string{
		"service.name": "tyk-ai-studio", "service.version": "9.9.9", "service.instance.id": "node-1",
		"tyk.edition": "ce", "tyk.plane": "control",
	} {
		if res[k] != v {
			t.Errorf("resource %s = %q, want %q (resource %v)", k, res[k], v, res)
		}
	}
}

// Push off (no OTEL_* endpoint): no options, so InitE is what it was and
// /metrics keeps the SDK's default resource in target_info.
func TestOTLPOffAddsNothing(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
	otlp, err := OTLPOptions(context.Background(), testIdentity)
	if err != nil || len(otlp) != 0 {
		t.Fatalf("OTLPOptions = %d options, %v; want none", len(otlp), err)
	}
	h, _, err := InitE(otlp...)
	if err != nil {
		t.Fatal(err)
	}
	body := scrape(t, h)
	if strings.Contains(body, "tyk_plane") || strings.Contains(body, "tyk-ai-studio") {
		t.Errorf("/metrics carries the OTLP resource with push off:\n%s", body)
	}
}

// Push only: no Prometheus reader, no handler, recording still reaches the
// collector.
func TestOTLPPushWithoutPrometheus(t *testing.T) {
	rcv := newOTLPReceiver(t)
	otlpEnv(t, rcv)
	otlp, err := OTLPOptions(context.Background(), testIdentity)
	if err != nil {
		t.Fatal(err)
	}
	h, shutdown, err := InitE(append(otlp, WithoutPrometheus())...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Init() })
	if h != nil || Handler() != nil {
		t.Error("a handler is served without the Prometheus reader")
	}
	RecordRequest(context.Background(), "app1", "openai", "gpt-4", 200)
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := rcv.last(t); got["aistudio_llm_requests_total"] == nil {
		t.Error("aistudio_llm_requests_total not pushed")
	}
}

// A bad protocol is an error for the caller to log, and metrics run without
// push. A collector that cannot be reached costs a warning; /metrics is
// unaffected.
func TestOTLPFailuresLeaveMetricsRunning(t *testing.T) {
	t.Run("bad protocol", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://127.0.0.1:1/v1/metrics")
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/json")
		otlp, err := OTLPOptions(context.Background(), testIdentity)
		if err == nil || len(otlp) != 0 {
			t.Fatalf("OTLPOptions = %d options, %v; want an error and none", len(otlp), err)
		}
	})
	t.Run("unreachable collector", func(t *testing.T) {
		logs := captureLog(t)
		dead := httptest.NewServer(http.NotFoundHandler())
		dead.Close() // nothing listens there now
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", dead.URL+"/v1/metrics")
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_TIMEOUT", "200")
		otlp, err := OTLPOptions(context.Background(), testIdentity)
		if err != nil {
			t.Fatal(err)
		}
		h, shutdown, err := InitE(otlp...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Init() })
		RecordRequest(context.Background(), "app1", "openai", "gpt-4", 200)
		if err := pushReader(t, otlp).ForceFlush(context.Background()); err != nil {
			t.Errorf("a failed export reached the reader as %v; it should be a warning only", err)
		}
		if !strings.Contains(logs.String(), "OTLP metrics export failed") {
			t.Errorf("no warning for the failed export: %s", logs.String())
		}
		if !strings.Contains(scrape(t, h), "aistudio_llm_requests_total") {
			t.Error("/metrics lost its series")
		}
		// The final flush fails within the minute after the first warning:
		// Shutdown still reports it.
		logs.Reset()
		_ = shutdown(context.Background())
		if !strings.Contains(logs.String(), "the last interval was not delivered") {
			t.Errorf("a failed final flush went unreported: %s", logs.String())
		}
	})
}

// pushReader returns the periodic reader OTLPOptions added.
func pushReader(t *testing.T, opts []Option) *sdkmetric.PeriodicReader {
	t.Helper()
	var cfg initConfig
	for _, o := range opts {
		o(&cfg)
	}
	if len(cfg.readers) != 1 {
		t.Fatalf("OTLPOptions added %d readers, want 1", len(cfg.readers))
	}
	r, ok := cfg.readers[0].(*sdkmetric.PeriodicReader)
	if !ok {
		t.Fatalf("OTLPOptions added a %T, want a periodic reader", cfg.readers[0])
	}
	return r
}
