package otelsetup

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	collmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// received is one export request seen by a test receiver.
type received struct {
	Signal  string // traces | metrics
	Path    string // HTTP only
	Headers map[string]string
}

type receiver struct {
	mu  sync.Mutex
	got []received
}

func (r *receiver) add(rec received) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, rec)
}

func (r *receiver) all() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.got...)
}

// grpcReceiver is an in-test OTLP/gRPC collector (no TLS).
type grpcReceiver struct {
	receiver
	addr string
	colltrace.UnimplementedTraceServiceServer
}

func newGRPCReceiver(t *testing.T) *grpcReceiver {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &grpcReceiver{addr: lis.Addr().String()}
	srv := grpc.NewServer()
	colltrace.RegisterTraceServiceServer(srv, r)
	collmetrics.RegisterMetricsServiceServer(srv, metricsService{r: r})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return r
}

func mdHeaders(ctx context.Context) map[string]string {
	out := map[string]string{}
	md, _ := metadata.FromIncomingContext(ctx)
	for k, v := range md {
		out[strings.ToLower(k)] = strings.Join(v, ",")
	}
	return out
}

func (r *grpcReceiver) Export(ctx context.Context, _ *colltrace.ExportTraceServiceRequest) (*colltrace.ExportTraceServiceResponse, error) {
	r.add(received{Signal: "traces", Headers: mdHeaders(ctx)})
	return &colltrace.ExportTraceServiceResponse{}, nil
}

// metricsService adapts the metrics Export method, which shares its name
// with the trace one.
type metricsService struct {
	collmetrics.UnimplementedMetricsServiceServer
	r *grpcReceiver
}

func (m metricsService) Export(ctx context.Context, _ *collmetrics.ExportMetricsServiceRequest) (*collmetrics.ExportMetricsServiceResponse, error) {
	m.r.add(received{Signal: "metrics", Headers: mdHeaders(ctx)})
	return &collmetrics.ExportMetricsServiceResponse{}, nil
}

// httpReceiver is an in-test OTLP/HTTP collector, plain or TLS.
type httpReceiver struct {
	receiver
	srv *httptest.Server
}

func newHTTPReceiver(t *testing.T, useTLS bool) *httpReceiver {
	t.Helper()
	r := &httpReceiver{}
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		headers := map[string]string{}
		for k, v := range req.Header {
			headers[strings.ToLower(k)] = strings.Join(v, ",")
		}
		sig := "traces"
		if strings.HasSuffix(req.URL.Path, "/v1/metrics") {
			sig = "metrics"
		}
		r.add(received{Signal: sig, Path: req.URL.Path, Headers: headers})
		w.Header().Set("Content-Type", "application/x-protobuf")
	})
	if useTLS {
		r.srv = httptest.NewTLSServer(h)
	} else {
		r.srv = httptest.NewServer(h)
	}
	t.Cleanup(r.srv.Close)
	return r
}

// caFile writes the TLS receiver's certificate as a CA bundle.
func (r *httpReceiver) caFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exportSpan(t *testing.T, exp sdktrace.SpanExporter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := exp.ExportSpans(ctx, tracetest.SpanStubs{{Name: "hop"}}.Snapshots()); err != nil {
		t.Fatalf("export spans: %v", err)
	}
	_ = exp.Shutdown(ctx)
}

func exportMetric(t *testing.T, exp sdkmetric.Exporter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rm := &metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{
		Name: "requests",
		Data: metricdata.Sum[int64]{Temporality: metricdata.CumulativeTemporality, IsMonotonic: true,
			DataPoints: []metricdata.DataPoint[int64]{{Value: 1, StartTime: time.Now(), Time: time.Now()}}},
	}}}}}
	if err := exp.Export(ctx, rm); err != nil {
		t.Fatalf("export metrics: %v", err)
	}
	_ = exp.Shutdown(ctx)
}

// wantOne asserts exactly one request of signal arrived and returns it.
func wantOne(t *testing.T, r *receiver, signal string) received {
	t.Helper()
	var hits []received
	for _, g := range r.all() {
		if g.Signal == signal {
			hits = append(hits, g)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("receiver got %d %s requests, want 1 (all: %+v)", len(hits), signal, r.all())
	}
	return hits[0]
}

// Explicit configs (Enterprise exporters file, host config): gRPC and
// http/protobuf exporters deliver to a receiver with headers sent and env:/
// file: secret references resolved, and nothing from OTEL_EXPORTER_OTLP_*
// leaks in.
func TestExplicitExportersDeliver(t *testing.T) {
	clearOTELEnv(t)
	// These must not reach an explicitly configured exporter.
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-leak=1")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "1")
	t.Setenv("OTELSETUP_TENANT", "tenant-7")
	secret := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("grpc", func(t *testing.T) {
		g := newGRPCReceiver(t)
		c := ExporterConfig{
			Endpoint: g.addr, TLS: TLSConfig{Insecure: true},
			Headers: map[string]string{"x-scope-orgid": "env:OTELSETUP_TENANT", "x-team": "file:" + secret},
		}
		exp, err := NewSpanExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		mexp, err := NewMetricExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportMetric(t, mexp)
		for _, sig := range []string{"traces", "metrics"} {
			h := wantOne(t, &g.receiver, sig).Headers
			if h["x-scope-orgid"] != "tenant-7" || h["x-team"] != "s3cret" || h["x-leak"] != "" {
				t.Errorf("%s headers = %v", sig, h)
			}
		}
	})

	t.Run("http/protobuf over TLS with a credential", func(t *testing.T) {
		h := newHTTPReceiver(t, true)
		host := strings.TrimPrefix(h.srv.URL, "https://")
		c := ExporterConfig{
			Protocol: ProtocolHTTPProtobuf, Endpoint: host, TLS: TLSConfig{CAFile: h.caFile(t)},
			Headers:     map[string]string{"Authorization": "file:" + secret},
			AuthHeaders: map[string]string{"dd-api-key": "k1"},
		}
		exp, err := NewSpanExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		mexp, err := NewMetricExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportMetric(t, mexp)
		for sig, path := range map[string]string{"traces": "/v1/traces", "metrics": "/v1/metrics"} {
			got := wantOne(t, &h.receiver, sig)
			if got.Path != path || got.Headers["authorization"] != "s3cret" || got.Headers["dd-api-key"] != "k1" || got.Headers["x-leak"] != "" {
				t.Errorf("%s: %+v", sig, got)
			}
			if got.Headers["content-encoding"] != "gzip" {
				t.Errorf("%s: not gzip-compressed by default: %v", sig, got.Headers)
			}
		}
	})

	// A gRPC endpoint may be a URL: the scheme sets transport security, as
	// for OTEL_EXPORTER_OTLP_ENDPOINT.
	t.Run("grpc http:// URL", func(t *testing.T) {
		g := newGRPCReceiver(t)
		c := ExporterConfig{Endpoint: "http://" + g.addr}
		exp, err := NewSpanExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		mexp, err := NewMetricExporter(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		exportMetric(t, mexp)
		wantOne(t, &g.receiver, "traces")
		wantOne(t, &g.receiver, "metrics")
	})
	t.Run("grpc https:// URL uses TLS", func(t *testing.T) {
		g := newGRPCReceiver(t) // plaintext: a TLS handshake fails
		exp, err := NewSpanExporter(context.Background(), ExporterConfig{Endpoint: "https://" + g.addr, Timeout: time.Second, Retry: RetryConfig{MaxElapsed: time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := exp.ExportSpans(ctx, tracetest.SpanStubs{{Name: "hop"}}.Snapshots()); err == nil {
			t.Fatal("an https:// gRPC endpoint was dialled without TLS")
		}
		_ = exp.Shutdown(ctx)
		if n := len(g.all()); n != 0 {
			t.Fatalf("receiver got %d requests over cleartext", n)
		}
	})

	t.Run("unresolvable secret", func(t *testing.T) {
		c := ExporterConfig{Endpoint: "c:4317", Headers: map[string]string{"x-team": "env:OTELSETUP_NOT_SET"}}
		if _, err := NewSpanExporter(context.Background(), c); err == nil || !strings.Contains(err.Error(), "OTELSETUP_NOT_SET") {
			t.Errorf("span exporter: %v", err)
		}
		if _, err := NewMetricExporter(context.Background(), c); err == nil {
			t.Error("metric exporter built with an unresolvable secret")
		}
	})
}

// The OTEL_* path: the SDK reads endpoint and headers from the environment;
// we only pick the protocol.
func TestEnvExportersDeliver(t *testing.T) {
	t.Run("grpc", func(t *testing.T) {
		g := newGRPCReceiver(t)
		setEnv(t, map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://" + g.addr,
			"OTEL_EXPORTER_OTLP_HEADERS":  "x-scope-orgid=tenant-1",
		})
		tr, err := ResolveTraces(LegacyTraceConfig{})
		if err != nil {
			t.Fatal(err)
		}
		exp, err := tr.SpanExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		m, err := ResolveMetrics()
		if err != nil {
			t.Fatal(err)
		}
		mexp, err := m.MetricExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportMetric(t, mexp)
		for _, sig := range []string{"traces", "metrics"} {
			if h := wantOne(t, &g.receiver, sig).Headers; h["x-scope-orgid"] != "tenant-1" {
				t.Errorf("%s headers = %v", sig, h)
			}
		}
	})

	t.Run("http/protobuf", func(t *testing.T) {
		h := newHTTPReceiver(t, false)
		setEnv(t, map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": h.srv.URL,
			"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
			"OTEL_EXPORTER_OTLP_HEADERS":  "x-scope-orgid=tenant-2",
		})
		tr, err := ResolveTraces(LegacyTraceConfig{})
		if err != nil {
			t.Fatal(err)
		}
		exp, err := tr.SpanExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		m, err := ResolveMetrics()
		if err != nil {
			t.Fatal(err)
		}
		mexp, err := m.MetricExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportMetric(t, mexp)
		for sig, path := range map[string]string{"traces": "/v1/traces", "metrics": "/v1/metrics"} {
			got := wantOne(t, &h.receiver, sig)
			if got.Path != path || got.Headers["x-scope-orgid"] != "tenant-2" {
				t.Errorf("%s: %+v", sig, got)
			}
		}
	})

	t.Run("disabled config builds nothing", func(t *testing.T) {
		if _, err := (SignalConfig{}).SpanExporter(context.Background()); err == nil {
			t.Error("span exporter built for a disabled config")
		}
		if _, err := (SignalConfig{}).MetricExporter(context.Background()); err == nil {
			t.Error("metric exporter built for a disabled config")
		}
	})
}

// The legacy TRACING_ENDPOINT: gRPC, a bare host:port dialled without TLS,
// exactly as before the OTEL_* support.
func TestLegacyEndpointDelivers(t *testing.T) {
	t.Run("grpc host:port", func(t *testing.T) {
		g := newGRPCReceiver(t)
		setEnv(t, map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "x-scope-orgid=tenant-3"})
		tr, err := ResolveTraces(LegacyTraceConfig{Enabled: true, Endpoint: g.addr})
		if err != nil {
			t.Fatal(err)
		}
		exp, err := tr.SpanExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		if h := wantOne(t, &g.receiver, "traces").Headers; h["x-scope-orgid"] != "tenant-3" {
			t.Errorf("headers = %v", h)
		}
	})
	t.Run("grpc http:// URL", func(t *testing.T) {
		g := newGRPCReceiver(t)
		setEnv(t, nil)
		tr, err := ResolveTraces(LegacyTraceConfig{Enabled: true, Endpoint: "http://" + g.addr})
		if err != nil {
			t.Fatal(err)
		}
		exp, err := tr.SpanExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		wantOne(t, &g.receiver, "traces")
	})
	// OTEL_EXPORTER_OTLP_[TRACES_]PROTOCOL applies to OTEL_* endpoints only:
	// TRACING_ENDPOINT stays gRPC, as it always was.
	t.Run("protocol env does not apply", func(t *testing.T) {
		g := newGRPCReceiver(t)
		setEnv(t, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/json"})
		tr, err := ResolveTraces(LegacyTraceConfig{Enabled: true, Endpoint: g.addr})
		if err != nil {
			t.Fatal(err)
		}
		if tr.Protocol != ProtocolGRPC {
			t.Fatalf("legacy protocol = %q, want grpc", tr.Protocol)
		}
		exp, err := tr.SpanExporter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		exportSpan(t, exp)
		wantOne(t, &g.receiver, "traces")
	})
}

// An OTLP/HTTP URL without a path gets the signal's default path; any other
// path is the full signal endpoint and is kept exactly as given.
func TestHTTPEndpointPath(t *testing.T) {
	cases := []struct {
		name, endpoint     string
		insecure           bool
		wantTraces, wantMx string
	}{
		{name: "URL without path", endpoint: "https://c:4318", wantTraces: "https://c:4318/v1/traces", wantMx: "https://c:4318/v1/metrics"},
		{name: "URL with /", endpoint: "http://c:4318/", wantTraces: "http://c:4318/v1/traces", wantMx: "http://c:4318/v1/metrics"},
		{name: "custom path", endpoint: "https://c/api/public/otel/v1/traces", wantTraces: "https://c/api/public/otel/v1/traces", wantMx: "https://c/api/public/otel/v1/traces"},
		{name: "custom path with query", endpoint: "https://c/ingest?x=1", wantTraces: "https://c/ingest?x=1", wantMx: "https://c/ingest?x=1"},
		{name: "host:port", endpoint: "c:4318", wantTraces: "https://c:4318/v1/traces", wantMx: "https://c:4318/v1/metrics"},
		{name: "host:port insecure", endpoint: "c:4318", insecure: true, wantTraces: "http://c:4318/v1/traces", wantMx: "http://c:4318/v1/metrics"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := prepared{ExporterConfig: ExporterConfig{Protocol: ProtocolHTTPProtobuf, Endpoint: tc.endpoint, TLS: TLSConfig{Insecure: tc.insecure}}}
			if got := p.httpEndpoint(tracesPath); got != tc.wantTraces {
				t.Errorf("traces: got %q, want %q", got, tc.wantTraces)
			}
			if got := p.httpEndpoint(metricsPath); got != tc.wantMx {
				t.Errorf("metrics: got %q, want %q", got, tc.wantMx)
			}
		})
	}
}

// The same over the wire: a collector URL without a path receives each
// signal on its standard path.
func TestHTTPEndpointWithoutPathDelivers(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	c := ExporterConfig{Protocol: ProtocolHTTPProtobuf, Compression: "none", Endpoint: srv.URL}
	exp, err := NewSpanExporter(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	exportSpan(t, exp)
	mexp, err := NewMetricExporter(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	exportMetric(t, mexp)
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(paths, ",") != "/v1/traces,/v1/metrics" {
		t.Fatalf("collector got POSTs on %v, want /v1/traces then /v1/metrics", paths)
	}
}
