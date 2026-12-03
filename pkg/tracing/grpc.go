package tracing

import (
	"context"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"google.golang.org/grpc/stats"
)

// GRPCServerHandler returns the stats handler that traces the hub<->edge gRPC
// calls a server receives: a server span per RPC, joined to the trace the
// caller sent in its metadata. Calls to the full method names in skip (a
// long-lived stream such as SubscribeToChanges, whose span would last as long
// as the connection) are not traced.
func GRPCServerHandler(skip ...string) stats.Handler {
	return otelgrpc.NewServerHandler(grpcOptions(skip)...)
}

// GRPCClientHandler returns the stats handler that traces the gRPC calls a
// client makes: a client span per RPC, whose context is sent to the server in
// the call's metadata. skip is as for GRPCServerHandler.
func GRPCClientHandler(skip ...string) stats.Handler {
	return otelgrpc.NewClientHandler(grpcOptions(skip)...)
}

func grpcOptions(skip []string) []otelgrpc.Option {
	skipped := make(map[string]bool, len(skip))
	for _, m := range skip {
		skipped[m] = true
	}
	return []otelgrpc.Option{
		// Studio's provider and propagator, looked up on every call so that
		// tracing.Init or Use takes effect whenever it runs.
		otelgrpc.WithTracerProvider(studioTracerProvider{}),
		otelgrpc.WithPropagators(studioPropagator{}),
		// No rpc.* metrics: they would appear on /metrics, which is the core
		// metrics set only.
		otelgrpc.WithMeterProvider(metricnoop.NewMeterProvider()),
		otelgrpc.WithFilter(func(info *stats.RPCTagInfo) bool {
			return !skipped[info.FullMethodName]
		}),
	}
}

// tracerProvider is the provider Studio creates spans from: the one Use
// installed, else the global one.
func tracerProvider() trace.TracerProvider {
	if in := injected.Load(); in != nil && in.provider != nil {
		return in.provider
	}
	return otel.GetTracerProvider()
}

// studioTracerProvider resolves tracerProvider on every span start, so a
// handler built before tracing.Init or Use still uses what they install.
type studioTracerProvider struct{ embedded.TracerProvider }

func (studioTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return studioTracer{name: name, opts: opts}
}

type studioTracer struct {
	embedded.Tracer
	name string
	opts []trace.TracerOption
}

func (t studioTracer) Start(ctx context.Context, spanName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return tracerProvider().Tracer(t.name, t.opts...).Start(ctx, spanName, opts...)
}

// studioPropagator resolves propagator() on every call, for the same reason.
type studioPropagator struct{}

func (studioPropagator) Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	propagator().Inject(ctx, carrier)
}

func (studioPropagator) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return propagator().Extract(ctx, carrier)
}

func (studioPropagator) Fields() []string { return propagator().Fields() }
