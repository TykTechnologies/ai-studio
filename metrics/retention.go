package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Retention of chat records, proxy logs and compliance events
// (services/retention). The dataset attribute is the table.
var (
	retentionRowsRemoved otelmetric.Int64Counter
	retentionRunSeconds  otelmetric.Float64Histogram
	retentionFailures    otelmetric.Int64Counter
)

func initRetention(meter failSoftMeter) {
	retentionRowsRemoved, _ = meter.Int64Counter("aistudio_retention_rows_removed_total",
		otelmetric.WithDescription("Rows removed because they were past their retention, by dataset and method (batch; late: chat records that came after their day was summed up, and were added to it). Rows can count twice when the database fails or the leader changes at the end of a run"),
	)
	retentionRunSeconds, _ = meter.Float64Histogram("aistudio_retention_run_seconds",
		otelmetric.WithDescription("Duration of a retention run that had something to do, by dataset, method and outcome (done, stopped, failed)"),
		otelmetric.WithUnit("s"),
	)
	retentionFailures, _ = meter.Int64Counter("aistudio_retention_failures_total",
		otelmetric.WithDescription("Failed retention runs, by dataset; each is tried again within ten minutes. With dataset all, nothing was removed from any; a wait because the clock may be wrong counts once for each reason, and only when it stops a pass"),
	)
}

// RecordRetentionRows counts the rows that a run removed.
func RecordRetentionRows(ctx context.Context, dataset, method string, rows int64) {
	if !initialized.Load() {
		return
	}
	retentionRowsRemoved.Add(ctx, rows, otelmetric.WithAttributes(attribute.String("dataset", dataset), attribute.String("method", method)))
}

// RecordRetentionRun records a run on dataset, whatever its outcome.
func RecordRetentionRun(ctx context.Context, dataset, method, outcome string, rows int64, seconds float64) {
	if !initialized.Load() {
		return
	}
	RecordRetentionRows(ctx, dataset, method, rows)
	retentionRunSeconds.Record(ctx, seconds, otelmetric.WithAttributes(
		attribute.String("dataset", dataset), attribute.String("method", method), attribute.String("outcome", outcome)))
}

// RecordRetentionFailure counts a failed run on dataset.
func RecordRetentionFailure(ctx context.Context, dataset string) {
	if !initialized.Load() {
		return
	}
	retentionFailures.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("dataset", dataset)))
}
