package metrics

import (
	"context"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
)

// OTLPOptions returns the InitE options for OTLP metrics push when the
// OTEL_* environment turns it on (epic design D2): a periodic reader over the
// OTLP exporter (interval from OTEL_METRIC_EXPORT_INTERVAL) and the node's
// resource, the one its traces carry. It returns no options when push is
// off, and an error, for the caller to log, when the environment is invalid;
// metrics then run without OTLP. With push on it also installs the
// rate-limited OpenTelemetry error handler (otelsetup.InstallErrorHandler).
func OTLPOptions(ctx context.Context, id otelsetup.Identity) ([]Option, error) {
	cfg, err := otelsetup.ResolveMetrics()
	if err != nil || !cfg.Enabled {
		return nil, err
	}
	res, err := otelsetup.Resource(ctx, id)
	if err != nil {
		return nil, err
	}
	exp, err := cfg.MetricExporter(ctx)
	if err != nil {
		return nil, err
	}
	otelsetup.InstallErrorHandler()
	return []Option{
		WithReader(sdkmetric.NewPeriodicReader(newWarnOnFailure(exp))),
		WithResource(res),
	}, nil
}

// warnOnFailure reports failed exports as a warning, at most once a minute
// with a count of the failures since (otelsetup.FailureReporter), instead of
// handing every failure to the OpenTelemetry error handler. A collector that
// cannot be reached costs a warning a minute; the process and /metrics carry
// on.
type warnOnFailure struct {
	sdkmetric.Exporter
	failures *otelsetup.FailureReporter
}

func newWarnOnFailure(exp sdkmetric.Exporter) *warnOnFailure {
	return &warnOnFailure{Exporter: exp, failures: &otelsetup.FailureReporter{
		Msg:      "metrics: OTLP metrics export failed; retrying at the next interval",
		FinalMsg: "metrics: OTLP metrics export failed; the last interval was not delivered",
	}}
}

func (w *warnOnFailure) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	if err := w.Exporter.Export(ctx, rm); err != nil {
		w.failures.Fail(err)
	}
	return nil
}

// Shutdown reports failures not yet warned about (such as the final flush,
// which the reader exports just before this), then shuts the exporter down.
func (w *warnOnFailure) Shutdown(ctx context.Context) error {
	w.failures.Flush()
	return w.Exporter.Shutdown(ctx)
}
