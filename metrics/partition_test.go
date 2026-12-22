package metrics

import (
	"context"
	"strings"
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
		`aistudio_partitions_created_total{`,
		`aistudio_partitions_dropped_total{`,
		`aistudio_partition_failures_total{`,
		`step="pre_drop",table="ledger"`,
	} {
		if !strings.Contains(body, series) {
			t.Errorf("missing %s", series)
		}
	}
}
