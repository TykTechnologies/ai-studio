package tracing

import (
	"context"
	"net"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"
)

// The handlers are built before Use, as a server or client created before
// Studio's tracing is set up would be; their spans still come from the
// provider Use installs, joined over the wire by its propagator. A skipped
// method has no span on either side.
func TestGRPCHandlersUseStudioTracingAndSkipMethods(t *testing.T) {
	watch := healthpb.Health_Watch_FullMethodName
	server := grpc.NewServer(grpc.StatsHandler(GRPCServerHandler(watch)))
	healthpb.RegisterHealthServer(server, health.NewServer())
	lis := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(GRPCClientHandler(watch)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	recorder := tracetest.NewSpanRecorder()
	Use(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), propagation.TraceContext{})
	t.Cleanup(func() { Use(nil, nil) })

	client := healthpb.NewHealthClient(conn)
	if _, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	cancel()
	server.GracefulStop()

	var clientSpan, serverSpan trace.SpanContext
	var serverParent trace.SpanContext
	for _, s := range recorder.Started() {
		switch {
		case s.Name() == "grpc.health.v1.Health/Watch":
			t.Errorf("the skipped Watch stream has a %s span", s.SpanKind())
		case s.Name() == "grpc.health.v1.Health/Check" && s.SpanKind() == trace.SpanKindClient:
			clientSpan = s.SpanContext()
		case s.Name() == "grpc.health.v1.Health/Check" && s.SpanKind() == trace.SpanKindServer:
			serverSpan, serverParent = s.SpanContext(), s.Parent()
		}
	}
	if !clientSpan.IsValid() || !serverSpan.IsValid() {
		t.Fatalf("Check spans from the provider installed with Use: client %v server %v", clientSpan, serverSpan)
	}
	if serverSpan.TraceID() != clientSpan.TraceID() || serverParent.SpanID() != clientSpan.SpanID() {
		t.Errorf("the server span is not the client span's child: client %v, server parent %v", clientSpan, serverParent)
	}
}
