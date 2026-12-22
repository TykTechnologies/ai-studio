package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Partition maintenance (pkg/partition). The table attribute is the
// partitioned parent, the step attribute what failed: inspect, create,
// retention, pre_drop or drop.
var (
	partitionsCreatedTotal   otelmetric.Int64Counter
	partitionsDroppedTotal   otelmetric.Int64Counter
	partitionsFailuresByStep otelmetric.Int64Counter
)

func initPartition(meter failSoftMeter) {
	partitionsCreatedTotal, _ = meter.Int64Counter("aistudio_partitions_created_total",
		otelmetric.WithDescription("Table partitions created ahead of time, by table"),
	)
	partitionsDroppedTotal, _ = meter.Int64Counter("aistudio_partitions_dropped_total",
		otelmetric.WithDescription("Table partitions dropped because they were past their retention, by table"),
	)
	partitionsFailuresByStep, _ = meter.Int64Counter("aistudio_partition_failures_total",
		otelmetric.WithDescription("Failed partition maintenance steps, by table and step (inspect, create, retention, pre_drop, drop); each is tried again at the next pass"),
	)
}

// RecordPartitionCreated counts one partition created for table.
func RecordPartitionCreated(ctx context.Context, table string) {
	if !initialized.Load() {
		return
	}
	partitionsCreatedTotal.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("table", table)))
}

// RecordPartitionDropped counts one partition of table dropped.
func RecordPartitionDropped(ctx context.Context, table string) {
	if !initialized.Load() {
		return
	}
	partitionsDroppedTotal.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("table", table)))
}

// RecordPartitionFailure counts one failed maintenance step on table.
func RecordPartitionFailure(ctx context.Context, table, step string) {
	if !initialized.Load() {
		return
	}
	partitionsFailuresByStep.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("table", table), attribute.String("step", step)))
}
