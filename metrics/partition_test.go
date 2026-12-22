package metrics

import (
	"context"
	"regexp"
	"testing"
)

func TestPartitionMetrics(t *testing.T) {
	h := Init()
	ctx := context.Background()
	RecordPartitionCreated(ctx, "ledger")
	RecordPartitionDropped(ctx, "ledger")
	RecordPartitionFailure(ctx, "ledger", "pre_drop")

	body := scrape(t, h)
	for _, series := range []string{
		`aistudio_partitions_created_total\{.*table="ledger"\} 1\n`,
		`aistudio_partitions_dropped_total\{.*table="ledger"\} 1\n`,
		`aistudio_partition_failures_total\{.*step="pre_drop",table="ledger"\} 1\n`,
	} {
		if !regexp.MustCompile(series).MatchString(body) {
			t.Errorf("missing %s", series)
		}
	}
}
