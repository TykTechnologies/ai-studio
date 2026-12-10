package metrics

import (
	"context"
	"strings"
	"testing"
)

func TestSpendAnomalyMetrics(t *testing.T) {
	h := Init()
	ctx := context.Background()

	ObserveSpendAnomalyRun(ctx, "roll", 0.25)
	RecordSpendAnomalyEvaluation(ctx, "hourly", 12, 2)
	RecordSpendAnomalyLateRows(ctx, 3)
	SetSpendAnomalyOutboxBacklog(ctx, 5)
	RecordSpendAnomalySkippedRun(ctx, "hourly")
	RecordSpendAnomalyContributorsSkipped(ctx, "hourly", 4)

	body := scrape(t, h)
	for _, name := range []string{
		"aistudio_spend_anomaly_run_duration_seconds",
		"aistudio_spend_anomaly_scopes_evaluated_total",
		"aistudio_spend_anomaly_candidates_total",
		"aistudio_spend_anomaly_late_rows_total",
		"aistudio_spend_anomaly_outbox_backlog",
		"aistudio_spend_anomaly_skipped_runs_total",
		"aistudio_spend_anomaly_contributors_skipped_total",
	} {
		if !strings.Contains(body, name) {
			t.Errorf("missing %s", name)
		}
	}
}
