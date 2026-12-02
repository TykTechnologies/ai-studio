package studio

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
)

// metricsFlushTimeout bounds the flush of the last OTLP metrics interval on
// Stop.
const metricsFlushTimeout = 5 * time.Second

// initMetrics sets up Studio's own metrics: the Prometheus reader when
// METRICS_ENABLED (or ENABLE_METRICS) is on, and OTLP push when the OTEL_*
// environment turns it on, on one MeterProvider. Neither failing stops
// Studio. It returns the flush for Stop, nil when nothing pushes.
func initMetrics(ctx context.Context, conf *config.AppConf, id otelsetup.Identity) metrics.Shutdown {
	otlp, err := metrics.OTLPOptions(ctx, id)
	if err != nil {
		logger.Warnf("OTLP metrics push disabled: %v", err)
	}
	if !conf.MetricsEnabled && len(otlp) == 0 {
		return nil
	}
	opts := otlp
	if !conf.MetricsEnabled {
		opts = append(opts, metrics.WithoutPrometheus())
	}
	_, shutdown, err := metrics.InitE(opts...)
	if err != nil {
		logger.Errorf("Metrics disabled: %v", err)
		return nil
	}
	if metrics.Handler() != nil {
		logger.Infof("Prometheus metrics enabled at %s", conf.MetricsPath)
	}
	if len(otlp) == 0 {
		return nil
	}
	logger.Info("OTLP metrics push enabled")
	return shutdown
}
