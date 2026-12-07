// Package tracing wires OpenTelemetry distributed tracing for the LLM proxy.
//
// Export is configured by the standard OTEL_* variables and the legacy
// ENABLE_TRACING / TRACING_ENDPOINT, resolved by pkg/otelsetup. When tracing
// is disabled the global provider stays OpenTelemetry's no-op implementation,
// so span creation on the request path costs nothing and callers never need
// to branch on whether it is on.
package tracing

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// TracerName is the instrumentation scope for every span this package's callers
// create.
const TracerName = "aistudio/proxy"

// Config describes how to export spans. Enabled and Endpoint are the legacy
// ENABLE_TRACING and TRACING_ENDPOINT; the standard OTEL_* variables are read
// from the environment on top of them (otelsetup.ResolveTraces): an OTEL
// trace endpoint turns export on and wins over Endpoint, and
// OTEL_TRACES_EXPORTER=none or OTEL_SDK_DISABLED=true turn it off.
type Config struct {
	Enabled bool
	// Endpoint is the OTLP collector address. A bare "host:port" is assumed to
	// be an insecure gRPC endpoint; an http:// or https:// URL sets the
	// transport security from the scheme.
	Endpoint       string
	ServiceName    string
	ServiceVersion string
	// InstanceID is service.instance.id: the Studio node ID or the
	// microgateway's edge ID.
	InstanceID string
	Edition    string // otelsetup.EditionCE or EditionEnt
	Plane      string // otelsetup.PlaneControl or PlaneEdge
}

// Shutdown flushes and stops the exporter. It is always non-nil, so callers can
// defer it unconditionally.
type Shutdown func(context.Context) error

func noopShutdown(context.Context) error { return nil }

// Init installs a global TracerProvider and the W3C trace context propagator.
//
// The propagator is installed even when tracing is disabled: it costs nothing,
// and it means an incoming traceparent is still carried through to the upstream
// provider so a caller's own tracing stays connected across the gateway.
//
// The sampler comes from OTEL_TRACES_SAMPLER / OTEL_TRACES_SAMPLER_ARG (read
// by the SDK); unset, it is parent-based always-on, as before.
//
// With export on, failed exports are logged as a warning at most once a
// minute with a count, and the rate-limited OpenTelemetry error handler is
// installed (otelsetup.InstallErrorHandler).
func Init(ctx context.Context, cfg Config) (Shutdown, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	signal, err := otelsetup.ResolveTraces(otelsetup.LegacyTraceConfig{Enabled: cfg.Enabled, Endpoint: cfg.Endpoint})
	if err != nil || !signal.Enabled {
		return noopShutdown, err
	}

	exporter, err := signal.SpanExporter(ctx)
	if err != nil {
		return noopShutdown, fmt.Errorf("creating OTLP trace exporter: %w", err)
	}
	res, err := otelsetup.Resource(ctx, otelsetup.Identity{
		ServiceName: cfg.ServiceName,
		Version:     cfg.ServiceVersion,
		InstanceID:  cfg.InstanceID,
		Edition:     cfg.Edition,
		Plane:       cfg.Plane,
	})
	if err != nil {
		_ = exporter.Shutdown(ctx)
		return noopShutdown, fmt.Errorf("building the trace resource: %w", err)
	}

	otelsetup.InstallErrorHandler()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(newWarnOnFailure(exporter)),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	// The endpoint is not logged: it may carry an ingest token.
	log.Info().Str("protocol", signal.Protocol).Bool("tracing_endpoint", signal.Endpoint != "").
		Msg("OpenTelemetry trace export enabled")

	return func(ctx context.Context) error {
		// Bound the flush so a wedged collector cannot hold up shutdown past the
		// gateway's own SHUTDOWN_TIMEOUT.
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return provider.Shutdown(ctx)
	}, nil
}

// exportReportInterval is how often failing span exports are reported;
// tests shorten it.
var exportReportInterval = otelsetup.DefaultReportInterval

// warnOnFailure reports failed span exports as a warning, at most once per
// exportReportInterval with a count, and returns nil so the batch processor
// does not hand each failure to the OpenTelemetry error handler.
type warnOnFailure struct {
	sdktrace.SpanExporter
	failures *otelsetup.FailureReporter
}

func newWarnOnFailure(exp sdktrace.SpanExporter) *warnOnFailure {
	return &warnOnFailure{SpanExporter: exp, failures: &otelsetup.FailureReporter{
		Interval: exportReportInterval,
		Msg:      "tracing: OTLP span export failed; retrying with the next batch",
		FinalMsg: "tracing: OTLP span export failed; the last spans were not delivered",
	}}
}

func (w *warnOnFailure) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := w.SpanExporter.ExportSpans(ctx, spans); err != nil {
		w.failures.Fail(err)
	}
	return nil
}

// Shutdown reports failures not yet warned about (such as the final flush,
// which the provider exports just before this), then shuts the exporter down.
func (w *warnOnFailure) Shutdown(ctx context.Context) error {
	w.failures.Flush()
	return w.SpanExporter.Shutdown(ctx)
}

// injected holds the provider and propagator installed with Use.
var injected atomic.Pointer[injectedTracing]

type injectedTracing struct {
	provider   trace.TracerProvider
	propagator propagation.TextMapPropagator
}

// Use makes Studio create spans from provider and carry trace context with
// propagator instead of the OpenTelemetry globals, which belong to an
// embedding host. A nil argument keeps the corresponding global.
func Use(provider trace.TracerProvider, propagator propagation.TextMapPropagator) {
	injected.Store(&injectedTracing{provider: provider, propagator: propagator})
}

func propagator() propagation.TextMapPropagator {
	if in := injected.Load(); in != nil && in.propagator != nil {
		return in.propagator
	}
	return otel.GetTextMapPropagator()
}

// Tracer returns the tracer every proxy span is created from.
func Tracer() trace.Tracer {
	if in := injected.Load(); in != nil && in.provider != nil {
		return in.provider.Tracer(TracerName)
	}
	return otel.Tracer(TracerName)
}

// ExtractIncoming returns a context carrying the trace parent from the inbound
// request headers, so gateway spans become children of the caller's trace
// rather than starting a disconnected one.
func ExtractIncoming(ctx context.Context, header map[string][]string) context.Context {
	return propagator().Extract(ctx, propagation.HeaderCarrier(header))
}

// InjectOutgoing writes the current trace context into the upstream request
// headers so the provider (or an in-cluster model server) can continue the trace.
// Baggage, whether injected here or copied from the client's request, is then
// reduced to the allowlist, and tracestate is removed (FilterTraceContext).
func InjectOutgoing(ctx context.Context, header map[string][]string) {
	propagator().Inject(ctx, propagation.HeaderCarrier(header))
	FilterTraceContext(header)
}
