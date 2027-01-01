package otelsetup

import (
	"context"
	"net"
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
)

// Every gRPC exporter limits the wait between two attempts to connect while its
// collector is down, so exports work soon after it is back. gRPC waits about 1,
// 1.6, 2.6 and 4.1 seconds before the first attempts, and then up to 2 minutes.
func TestGRPCExportersReconnectSoon(t *testing.T) {
	if grpcReconnectWait > 5*time.Second {
		t.Errorf("grpcReconnectWait is %s: exports fail for that long after the collector is back", grpcReconnectWait)
	}
	defer func(d time.Duration) { grpcReconnectWait = d }(grpcReconnectWait)
	grpcReconnectWait = 100 * time.Millisecond
	clearOTELEnv(t)
	type send func(context.Context) error
	// Without a shutdown, they would go on trying to connect.
	stopAtEnd := func(shutdown func(context.Context) error) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = shutdown(ctx)
		})
	}
	spans := func(e sdktrace.SpanExporter, err error) (send, error) {
		if err != nil {
			return nil, err
		}
		stopAtEnd(e.Shutdown)
		return func(ctx context.Context) error {
			return e.ExportSpans(ctx, tracetest.SpanStubs{{Name: "s"}}.Snapshots())
		}, nil
	}
	metrics := func(e sdkmetric.Exporter, err error) (send, error) {
		if err != nil {
			return nil, err
		}
		stopAtEnd(e.Shutdown)
		return func(ctx context.Context) error { return e.Export(ctx, &metricdata.ResourceMetrics{}) }, nil
	}
	cfg := func(addr string) ExporterConfig {
		return ExporterConfig{Endpoint: addr, TLS: TLSConfig{Insecure: true}}
	}
	signal := SignalConfig{Enabled: true, Protocol: ProtocolGRPC}
	var wg sync.WaitGroup
	defer wg.Wait()
	for name, build := range map[string]func(addr string) (send, error){
		"spans":   func(addr string) (send, error) { return spans(NewSpanExporter(t.Context(), cfg(addr))) },
		"metrics": func(addr string) (send, error) { return metrics(NewMetricExporter(t.Context(), cfg(addr))) },
		"TRACING_ENDPOINT": func(addr string) (send, error) {
			return spans(SignalConfig{Enabled: true, Endpoint: "http://" + addr}.SpanExporter(t.Context()))
		},
		"OTEL_* spans": func(addr string) (send, error) {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
			return spans(signal.SpanExporter(t.Context()))
		},
		"OTEL_* metrics": func(addr string) (send, error) {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
			return metrics(signal.MetricExporter(t.Context()))
		},
	} {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		export, err := build(lis.Addr().String())
		if err != nil {
			t.Fatal(name, err)
		}
		wg.Go(func() {
			defer lis.Close()
			try := func() error {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				return export(ctx)
			}
			wg.Go(func() { _ = try() }) // starts the first attempt to connect
			// 7 seconds or more with gRPC's own waits, little over 1 with the limit.
			_ = lis.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
			for i := range 5 {
				conn, err := lis.Accept()
				if err != nil {
					t.Errorf("%s: attempt %d to connect: %v", name, i+1, err)
					return
				}
				conn.Close()
			}

			_ = lis.(*net.TCPListener).SetDeadline(time.Time{})
			r := &grpcReceiver{}
			srv := grpc.NewServer()
			colltrace.RegisterTraceServiceServer(srv, r)
			collmetrics.RegisterMetricsServiceServer(srv, metricsService{r: r})
			go func() { _ = srv.Serve(lis) }()
			defer srv.Stop()
			back := time.Now()
			for err = try(); err != nil; err = try() {
				if time.Since(back) > 5*time.Second {
					t.Errorf("%s: exports still fail 5 seconds after the collector is back: %v", name, err)
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}
