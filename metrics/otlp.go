package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
)

// OTLPOptions returns the InitE options for OTLP metrics push when the
// OTEL_* environment turns it on (epic design D2): a periodic reader over the
// OTLP exporter (interval from OTEL_METRIC_EXPORT_INTERVAL) and the node's
// resource, the one its traces carry. It returns no options when push is
// off, and an error, for the caller to log, when the environment is invalid;
// metrics then run without OTLP.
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
	return []Option{
		WithReader(sdkmetric.NewPeriodicReader(&warnOnFailure{Exporter: exp})),
		WithResource(res),
	}, nil
}

// exportWarnInterval is how often a failing export is reported.
const exportWarnInterval = time.Minute

// warnOnFailure reports failed exports as a warning, at most once per
// exportWarnInterval with a count of the failures since, instead of handing
// every failure to the OpenTelemetry error handler. A collector that cannot
// be reached costs a warning a minute; the process and /metrics carry on.
type warnOnFailure struct {
	sdkmetric.Exporter

	mu       sync.Mutex
	lastWarn time.Time
	failed   int
}

func (w *warnOnFailure) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	err := w.Exporter.Export(ctx, rm)
	if err == nil {
		return nil
	}
	w.mu.Lock()
	w.failed++
	if time.Since(w.lastWarn) < exportWarnInterval {
		w.mu.Unlock()
		return nil
	}
	failed := w.failed
	w.failed, w.lastWarn = 0, time.Now()
	w.mu.Unlock()
	log.Warn().Err(err).Int("failed_exports", failed).Msg("metrics: OTLP metrics export failed; retrying at the next interval")
	return nil
}

// Shutdown reports failures not yet warned about (such as the final flush,
// which the reader exports just before this), then shuts the exporter down.
func (w *warnOnFailure) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	failed := w.failed
	w.failed = 0
	w.mu.Unlock()
	if failed > 0 {
		log.Warn().Int("failed_exports", failed).Msg("metrics: OTLP metrics export failed; the last interval was not delivered")
	}
	return w.Exporter.Shutdown(ctx)
}
