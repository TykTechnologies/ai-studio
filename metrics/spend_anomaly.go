package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Spend anomaly detection (TAS-64, services/spendanomaly). The kind
// attribute is the job: roll (the hourly rollups), hourly, daily or
// early_signal (evaluation runs).
var (
	spendAnomalyRunDuration     otelmetric.Float64Histogram
	spendAnomalyScopesEvaluated otelmetric.Int64Counter
	spendAnomalyCandidates      otelmetric.Int64Counter
	spendAnomalyLateRows        otelmetric.Int64Counter
	spendAnomalyOutboxBacklog   otelmetric.Int64Gauge
	spendAnomalySkippedRuns     otelmetric.Int64Counter
	spendAnomalyNoContributors  otelmetric.Int64Counter
)

func initSpendAnomaly(meter failSoftMeter) {
	spendAnomalyRunDuration, _ = meter.Float64Histogram("aistudio_spend_anomaly_run_duration_seconds",
		otelmetric.WithDescription("Duration of a spend anomaly job, by kind (roll, hourly, daily, early_signal)"),
		otelmetric.WithUnit("s"),
	)
	spendAnomalyScopesEvaluated, _ = meter.Int64Counter("aistudio_spend_anomaly_scopes_evaluated_total",
		otelmetric.WithDescription("Scope and currency pairs evaluated for spend anomalies, by kind"),
	)
	spendAnomalyCandidates, _ = meter.Int64Counter("aistudio_spend_anomaly_candidates_total",
		otelmetric.WithDescription("Spend anomaly candidates found, by kind"),
	)
	spendAnomalyLateRows, _ = meter.Int64Counter("aistudio_spend_anomaly_late_rows_total",
		otelmetric.WithDescription("Chat records that arrived for an hour already evaluated for spend anomalies. A restart or leader change may count those of the last two minutes again."),
	)
	spendAnomalyOutboxBacklog, _ = meter.Int64Gauge("aistudio_spend_anomaly_outbox_backlog",
		otelmetric.WithDescription("Spend anomaly events written but not yet published"),
	)
	spendAnomalySkippedRuns, _ = meter.Int64Counter("aistudio_spend_anomaly_skipped_runs_total",
		otelmetric.WithDescription("Spend anomaly ticks skipped because the previous run was still in flight"),
	)
	spendAnomalyNoContributors, _ = meter.Int64Counter("aistudio_spend_anomaly_contributors_skipped_total",
		otelmetric.WithDescription("Spend anomaly candidates recorded without contributors because a window had more than the cap, by kind"),
	)
}

func kindAttr(kind string) otelmetric.MeasurementOption {
	return otelmetric.WithAttributes(attribute.String("kind", kind))
}

// ObserveSpendAnomalyRun records the duration of one spend anomaly job.
func ObserveSpendAnomalyRun(ctx context.Context, kind string, seconds float64) {
	if !initialized.Load() {
		return
	}
	spendAnomalyRunDuration.Record(ctx, seconds, kindAttr(kind))
}

// RecordSpendAnomalyEvaluation counts the scopes an evaluation run evaluated
// and the candidates it found.
func RecordSpendAnomalyEvaluation(ctx context.Context, kind string, scopes, candidates int) {
	if !initialized.Load() {
		return
	}
	spendAnomalyScopesEvaluated.Add(ctx, int64(scopes), kindAttr(kind))
	spendAnomalyCandidates.Add(ctx, int64(candidates), kindAttr(kind))
}

// RecordSpendAnomalyLateRows counts chat records that arrived for an hour
// already evaluated.
func RecordSpendAnomalyLateRows(ctx context.Context, n int64) {
	if !initialized.Load() || n <= 0 {
		return
	}
	spendAnomalyLateRows.Add(ctx, n)
}

// SetSpendAnomalyOutboxBacklog records the events waiting to be published.
func SetSpendAnomalyOutboxBacklog(ctx context.Context, n int64) {
	if !initialized.Load() {
		return
	}
	spendAnomalyOutboxBacklog.Record(ctx, n)
}

// RecordSpendAnomalySkippedRun counts a tick skipped while a run was in
// flight.
func RecordSpendAnomalySkippedRun(ctx context.Context, kind string) {
	if !initialized.Load() {
		return
	}
	spendAnomalySkippedRuns.Add(ctx, 1, kindAttr(kind))
}

// RecordSpendAnomalyContributorsSkipped counts candidates recorded without
// contributors because their window was past the contributor cap.
func RecordSpendAnomalyContributorsSkipped(ctx context.Context, kind string, n int) {
	if !initialized.Load() || n <= 0 {
		return
	}
	spendAnomalyNoContributors.Add(ctx, int64(n), kindAttr(kind))
}
