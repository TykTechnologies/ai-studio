package studio

import (
	"context"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// metricsFlushTimeout bounds the flush of the last OTLP metrics interval on
// Stop.
const metricsFlushTimeout = 5 * time.Second

// initMetrics sets up Studio's own metrics: the Prometheus reader when
// METRICS_ENABLED (or ENABLE_METRICS) is on, and OTLP push when the OTEL_*
// environment turns it on, on one MeterProvider. extra are further push
// readers (the Enterprise exporters-file entries with core_metrics: true, see
// coreMetricReaders); the provider then owns them. Neither failing stops
// Studio. It returns the flush for Stop, nil when nothing pushes.
func initMetrics(ctx context.Context, conf *config.AppConf, id otelsetup.Identity, extra []sdkmetric.Reader) metrics.Shutdown {
	otlp, err := metrics.OTLPOptions(ctx, id)
	if err != nil {
		logger.Warnf("OTLP metrics push disabled: %v", err)
	}
	if len(extra) > 0 && len(otlp) == 0 {
		// The extra readers push with the node's resource too.
		res, err := otelsetup.Resource(ctx, id)
		if err != nil {
			logger.Warnf("Metrics resource: %v", err)
		} else {
			otlp = append(otlp, metrics.WithResource(res))
		}
	}
	for _, r := range extra {
		otlp = append(otlp, metrics.WithReader(r))
	}
	pushing := len(otlp) > 0
	if !conf.MetricsEnabled && !pushing {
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
	if !pushing {
		return nil
	}
	if len(extra) > 0 {
		logger.Infof("OTLP metrics push enabled for %d agent tracing exporter(s) with core_metrics", len(extra))
	}
	logger.Info("OTLP metrics push enabled")
	return shutdown
}

// coreMetricReaders returns the readers the agent tracing service built for
// exporters-file entries with core_metrics: true. It must be called after
// the service started (InitAgentTracing), since Start builds them.
func coreMetricReaders(svc agenttracing.Service) []sdkmetric.Reader {
	if p, ok := svc.(agenttracing.CoreMetricReaders); ok {
		return p.CoreMetricReaders()
	}
	return nil
}
