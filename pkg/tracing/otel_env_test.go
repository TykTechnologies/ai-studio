package tracing

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// isolate blanks the OTEL_* environment and puts the no-op provider back, so
// one test's Init cannot leak into the next.
func isolate(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "OTEL_") {
			t.Setenv(name, "")
		}
	}
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })
}

// export is one OTLP trace request seen by a test receiver.
type export struct {
	headers  map[string]string
	resource map[string]string
	spans    int
}

type sink struct {
	mu  sync.Mutex
	got []export
}

func (s *sink) add(h map[string]string, req *colltrace.ExportTraceServiceRequest) {
	e := export{headers: h, resource: map[string]string{}}
	for _, rs := range req.GetResourceSpans() {
		for _, kv := range rs.GetResource().GetAttributes() {
			e.resource[kv.GetKey()] = kv.GetValue().GetStringValue()
		}
		for _, ss := range rs.GetScopeSpans() {
			e.spans += len(ss.GetSpans())
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e)
}

func (s *sink) exports() []export {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]export(nil), s.got...)
}

type grpcSink struct {
	sink
	colltrace.UnimplementedTraceServiceServer
}

func (g *grpcSink) Export(ctx context.Context, req *colltrace.ExportTraceServiceRequest) (*colltrace.ExportTraceServiceResponse, error) {
	h := map[string]string{}
	md, _ := metadata.FromIncomingContext(ctx)
	for k, v := range md {
		h[strings.ToLower(k)] = strings.Join(v, ",")
	}
	g.add(h, req)
	return &colltrace.ExportTraceServiceResponse{}, nil
}

// newGRPCSink starts an OTLP/gRPC trace receiver and returns its address.
func newGRPCSink(t *testing.T) (*grpcSink, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &grpcSink{}
	srv := grpc.NewServer()
	colltrace.RegisterTraceServiceServer(srv, g)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return g, lis.Addr().String()
}

// newHTTPSink starts an OTLP/HTTP trace receiver (uncompressed protobuf).
func newHTTPSink(t *testing.T) (*sink, string) {
	t.Helper()
	s := &sink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req colltrace.ExportTraceServiceRequest
		if r.URL.Path != "/v1/traces" || proto.Unmarshal(body, &req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		h := map[string]string{}
		for k, v := range r.Header {
			h[strings.ToLower(k)] = strings.Join(v, ",")
		}
		s.add(h, &req)
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(srv.Close)
	return s, srv.URL
}

// emitOne starts and ends one root span, then flushes it with shutdown.
func emitOne(t *testing.T, shutdown Shutdown) {
	t.Helper()
	_, span := Tracer().Start(context.Background(), "chat gpt-4o")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

// With nothing configured, Init leaves the no-op provider in place.
func TestInitOffByDefault(t *testing.T) {
	isolate(t)
	if _, err := Init(context.Background(), Config{ServiceVersion: "test"}); err != nil {
		t.Fatal(err)
	}
	_, span := Tracer().Start(context.Background(), "chat gpt-4o")
	defer span.End()
	if span.SpanContext().IsValid() {
		t.Fatal("a recording provider was installed with no tracing configuration")
	}
}

// OTEL_EXPORTER_OTLP_ENDPOINT alone turns export on, over gRPC and
// http/protobuf, with OTEL_EXPORTER_OTLP_HEADERS delivered and the
// plane-identifying resource on the spans.
func TestInitFromOTELEnv(t *testing.T) {
	cases := []struct {
		name  string
		plane string
	}{
		{"grpc control plane", otelsetup.PlaneControl},
		{"http/protobuf edge", otelsetup.PlaneEdge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			var s *sink
			if strings.HasPrefix(tc.name, "grpc") {
				g, addr := newGRPCSink(t)
				s = &g.sink
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
			} else {
				var url string
				s, url = newHTTPSink(t)
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)
				t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			}
			t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-scope-orgid=tenant-1")

			shutdown, err := Init(context.Background(), Config{
				ServiceVersion: "2.4.0", InstanceID: "node-1", Edition: otelsetup.EditionCE, Plane: tc.plane,
			})
			if err != nil {
				t.Fatal(err)
			}
			emitOne(t, shutdown)

			got := s.exports()
			if len(got) != 1 || got[0].spans != 1 {
				t.Fatalf("receiver got %+v, want one request with one span", got)
			}
			if got[0].headers["x-scope-orgid"] != "tenant-1" {
				t.Errorf("headers = %v", got[0].headers)
			}
			want := map[string]string{
				"service.name": otelsetup.DefaultServiceName(tc.plane), "service.version": "2.4.0",
				"service.instance.id": "node-1", "tyk.edition": "ce", "tyk.plane": tc.plane,
			}
			for k, v := range want {
				if got[0].resource[k] != v {
					t.Errorf("resource %s = %q, want %q (all: %v)", k, got[0].resource[k], v, got[0].resource)
				}
			}
		})
	}
}

// ENABLE_TRACING + TRACING_ENDPOINT still export, to the legacy endpoint.
func TestInitLegacyEndpointExports(t *testing.T) {
	isolate(t)
	g, addr := newGRPCSink(t)
	shutdown, err := Init(context.Background(), Config{Enabled: true, Endpoint: addr, ServiceName: "tyk-ai-studio"})
	if err != nil {
		t.Fatal(err)
	}
	emitOne(t, shutdown)
	if got := g.exports(); len(got) != 1 || got[0].resource["service.name"] != "tyk-ai-studio" {
		t.Fatalf("receiver got %+v", got)
	}
}

// OTEL_TRACES_EXPORTER=none and OTEL_SDK_DISABLED=true win over both the
// OTEL endpoint and ENABLE_TRACING.
func TestInitTurnedOffByEnv(t *testing.T) {
	for _, off := range []string{"OTEL_TRACES_EXPORTER=none", "OTEL_SDK_DISABLED=true"} {
		t.Run(off, func(t *testing.T) {
			isolate(t)
			k, v, _ := strings.Cut(off, "=")
			t.Setenv(k, v)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4317")
			if _, err := Init(context.Background(), Config{Enabled: true, Endpoint: "127.0.0.1:4317"}); err != nil {
				t.Fatal(err)
			}
			_, span := Tracer().Start(context.Background(), "chat gpt-4o")
			defer span.End()
			if span.SpanContext().IsValid() {
				t.Fatal("export is on")
			}
		})
	}
}

// OTEL_TRACES_SAMPLER=parentbased_traceidratio with ARG 0.1 samples about a
// tenth of root traces and always follows an inbound traceparent's decision.
func TestInitSamplerFromEnv(t *testing.T) {
	isolate(t)
	_, addr := newGRPCSink(t)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://"+addr)
	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.1")
	shutdown, err := Init(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(ctx)
	})

	// Binomial(10000, 0.1): sd = 30, so 800..1200 is more than 6 sd wide.
	const roots = 10000
	sampled := 0
	for i := 0; i < roots; i++ {
		_, span := Tracer().Start(context.Background(), "root")
		if span.SpanContext().IsSampled() {
			sampled++
		}
		span.End()
	}
	if sampled < 800 || sampled > 1200 {
		t.Errorf("%d of %d root traces sampled, want about 10%%", sampled, roots)
	}

	for _, flags := range []trace.TraceFlags{trace.FlagsSampled, 0} {
		for i := 0; i < 200; i++ {
			parent := trace.NewSpanContext(trace.SpanContextConfig{
				TraceID: trace.TraceID{byte(i), byte(i >> 8), 1}, SpanID: trace.SpanID{1}, TraceFlags: flags, Remote: true,
			})
			ctx := trace.ContextWithRemoteSpanContext(context.Background(), parent)
			_, span := Tracer().Start(ctx, "hop")
			if span.SpanContext().IsSampled() != parent.IsSampled() {
				t.Fatalf("parent sampled=%v, child sampled=%v: the caller's decision was not followed", parent.IsSampled(), span.SpanContext().IsSampled())
			}
			span.End()
		}
	}
}

// Without OTEL_TRACES_SAMPLER the default is unchanged: parent-based
// always-on, so every root is sampled and an unsampled parent is followed.
func TestInitDefaultSampler(t *testing.T) {
	isolate(t)
	_, addr := newGRPCSink(t)
	shutdown, err := Init(context.Background(), Config{Enabled: true, Endpoint: addr})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(ctx)
	})
	_, root := Tracer().Start(context.Background(), "root")
	defer root.End()
	if !root.SpanContext().IsSampled() {
		t.Error("root span not sampled by default")
	}
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, Remote: true})
	_, child := Tracer().Start(trace.ContextWithRemoteSpanContext(context.Background(), parent), "hop")
	defer child.End()
	if child.SpanContext().IsSampled() {
		t.Error("an unsampled parent was not followed")
	}
}
