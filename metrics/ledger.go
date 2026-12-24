package metrics

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

var (
	ledgerCallsTotal otelmetric.Int64Counter

	ledgerClassifierBlocks   otelmetric.Int64Counter
	ledgerClassifierDuration otelmetric.Float64Histogram
	ledgerClassifierCost     otelmetric.Float64Counter
	ledgerClassifierQueue    atomic.Pointer[func() int64]
)

func initLedger(meter failSoftMeter) {
	ledgerCallsTotal, _ = meter.Int64Counter("aistudio_ledger_calls_total",
		otelmetric.WithDescription("Coding agent calls handed to the context ledger on this gateway, by outcome (recorded, not_covered, too_large, queue_full, sink_full, error), and recorded calls whose rows were given up before the hub had them (not_delivered)"),
	)
	ledgerClassifierBlocks, _ = meter.Int64Counter("aistudio_ledger_classifier_blocks_total",
		otelmetric.WithDescription("Blocks the context ledger's classifier model could be asked about on this gateway, by outcome (classified, reused, unusable, timeout, error, paused, budget, privacy, dropped, sampled_out, no_text)"),
	)
	ledgerClassifierDuration, _ = meter.Float64Histogram("aistudio_ledger_classifier_call_duration_seconds",
		otelmetric.WithDescription("Calls to the context ledger's classifier model, by outcome (answered, timeout, error)"),
		otelmetric.WithExplicitBucketBoundaries(0.05, 0.1, 0.2, 0.3, 0.5, 0.75, 1, 1.5, 2, 3),
	)
	ledgerClassifierCost, _ = meter.Float64Counter("aistudio_ledger_classifier_cost_total",
		otelmetric.WithDescription("Estimated cost of the calls to the context ledger's classifier model, in units of the currency. aistudio_llm_cost_total has it too, in units of 1/10,000"),
	)
	_, _ = meter.Int64ObservableGauge("aistudio_ledger_classifier_queue_depth",
		otelmetric.WithDescription("Calls to the context ledger's classifier model waiting to be made on this gateway"),
		otelmetric.WithInt64Callback(func(_ context.Context, o otelmetric.Int64Observer) error {
			if fn := ledgerClassifierQueue.Load(); fn != nil {
				o.Observe((*fn)())
			}
			return nil
		}),
	)
}

// RecordLedgerCall counts a call by what became of its ledger rows.
func RecordLedgerCall(outcome string) {
	if !initialized.Load() {
		return
	}
	ledgerCallsTotal.Add(context.Background(), 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

// SetLedgerClassifierQueueDepth sets what reports the classifier's queue.
func SetLedgerClassifierQueueDepth(fn func() int64) { ledgerClassifierQueue.Store(&fn) }

// RecordLedgerClassifierBlock counts a block the classifier could be asked about
// by what became of it.
func RecordLedgerClassifierBlock(outcome string) {
	if !initialized.Load() {
		return
	}
	ledgerClassifierBlocks.Add(context.Background(), 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

// RecordLedgerClassifierCall records a call to the classifier.
func RecordLedgerClassifierCall(outcome string, took time.Duration) {
	if !initialized.Load() {
		return
	}
	ledgerClassifierDuration.Record(context.Background(), took.Seconds(), otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

// RecordLedgerClassifierCost adds the estimated cost of a call to the classifier,
// in units of its currency.
func RecordLedgerClassifierCost(currency string, cost float64) {
	if !initialized.Load() || cost <= 0 {
		return
	}
	ledgerClassifierCost.Add(context.Background(), cost, otelmetric.WithAttributes(attribute.String("currency", currency)))
}
