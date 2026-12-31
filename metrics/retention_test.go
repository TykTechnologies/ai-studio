package metrics

import (
	"context"
	"regexp"
	"testing"
)

func TestRetentionMetrics(t *testing.T) {
	h := Init()
	ctx := context.Background()
	RecordRetentionRun(ctx, "proxy_logs", "batch", "stopped", 1000, 2)
	RecordRetentionRun(ctx, "proxy_logs", "batch", "done", 7, 1)
	RecordRetentionFailure(ctx, "llm_chat_records")

	body := scrape(t, h)
	for _, series := range []string{
		`aistudio_retention_rows_removed_total\{dataset="proxy_logs",method="batch".*\} 1007\n`,
		`aistudio_retention_run_seconds_sum\{dataset="proxy_logs",method="batch",.*outcome="stopped"\} 2\n`,
		`aistudio_retention_run_seconds_count\{dataset="proxy_logs",method="batch",.*outcome="done"\} 1\n`,
		`aistudio_retention_failures_total\{dataset="llm_chat_records".*\} 1\n`,
	} {
		if !regexp.MustCompile(series).MatchString(body) {
			t.Errorf("missing %s", series)
		}
	}
}
