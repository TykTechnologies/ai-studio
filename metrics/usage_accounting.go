package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Usage that reached a chat record without the vendor's own count, or
// without a price (C-M10, E-L7).
var (
	estimatedUsageTotal otelmetric.Int64Counter
	unpricedUsageTotal  otelmetric.Int64Counter
)

func initUsageAccounting(meter failSoftMeter) {
	estimatedUsageTotal, _ = meter.Int64Counter("aistudio_llm_estimated_usage_total",
		otelmetric.WithDescription("Streamed exchanges charged from estimated token counts because the vendor's usage never arrived, by vendor and reason (blocked, upstream_error, client_gone, timeout, no_usage)"),
	)
	unpricedUsageTotal, _ = meter.Int64Counter("aistudio_llm_unpriced_usage_total",
		otelmetric.WithDescription("Exchanges with tokens recorded at zero cost because their model has no price, by vendor and LLM"),
	)
}

// RecordEstimatedUsage counts an exchange charged from estimated tokens.
// reason is one of a small fixed set, so the label stays bounded.
func RecordEstimatedUsage(ctx context.Context, vendor, reason string) {
	if !initialized.Load() {
		return
	}
	estimatedUsageTotal.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("vendor", vendor),
		attribute.String("reason", reason),
	))
}

// RecordUnpricedUsage counts an exchange recorded at zero cost because its
// model has no price. llm is the LLM's name: the model's is whatever the
// caller or vendor sent, too many values for a label.
func RecordUnpricedUsage(ctx context.Context, vendor, llm string) {
	if !initialized.Load() {
		return
	}
	unpricedUsageTotal.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("vendor", vendor),
		attribute.String("llm", llm),
	))
}
