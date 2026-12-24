package metrics

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

var (
	ledgerClassifierBlocks   otelmetric.Int64Counter
	ledgerClassifierDuration otelmetric.Float64Histogram
	ledgerClassifierCost     otelmetric.Float64Counter
	ledgerClassifierQueue    atomic.Pointer[func() int64]

	ledgerCallsTotal      otelmetric.Int64Counter
	ledgerOverLimitTotal  otelmetric.Int64Counter
	ledgerGivenUpTotal    otelmetric.Int64Counter
	ledgerRuleFailures    otelmetric.Int64Counter
	ledgerUnarchivedTotal otelmetric.Int64Counter
	ledgerRollupLag       atomic.Int64 // time.Duration
)

func initLedger(meter failSoftMeter) {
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
	ledgerCallsTotal, _ = meter.Int64Counter("aistudio_ledger_calls_total",
		otelmetric.WithDescription("Coding agent calls handed to the context ledger on this gateway, by outcome (recorded, not_covered, too_large, queue_full, sink_full, error), and recorded calls whose rows were given up before the hub had them (not_delivered)"),
	)
	ledgerOverLimitTotal, _ = meter.Int64Counter("aistudio_ledger_sessions_over_limit_total",
		otelmetric.WithDescription("Coding agent sessions over the size limit of the context ledger's rollups. Their later calls are counted without a breakdown. A session can count more than once"),
	)
	ledgerGivenUpTotal, _ = meter.Int64Counter("aistudio_ledger_sessions_given_up_total",
		otelmetric.WithDescription("Coding agent sessions whose context ledger rollups could not be computed for days until their raw rows expired. They stay as last computed"),
	)
	ledgerRuleFailures, _ = meter.Int64Counter("aistudio_ledger_rule_failures_total",
		otelmetric.WithDescription("Coding agent sessions a rule for insights could not be applied to, by rule and reason (error, slow), or whose insights could not be stored (rule all, reason store). Their rollups are not affected"),
	)
	ledgerUnarchivedTotal, _ = meter.Int64Counter("aistudio_ledger_calls_unarchived_total",
		otelmetric.WithDescription("Calls found in a day of the context ledger that was archived before they came. Their raw rows expire without being in the archive. Not counted are those that came after the day was removed as well"),
	)
	_, _ = meter.Float64ObservableGauge("aistudio_ledger_rollup_lag_seconds",
		otelmetric.WithDescription("Age of the oldest change to a coding agent session that is not in the context ledger's rollups yet; 0 on a replica that does not lead. A few minutes are normal"),
		otelmetric.WithFloat64Callback(func(_ context.Context, o otelmetric.Float64Observer) error {
			o.Observe(time.Duration(ledgerRollupLag.Load()).Seconds())
			return nil
		}),
	)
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

// RecordLedgerCall counts a call by what became of its ledger rows.
func RecordLedgerCall(outcome string) {
	if !initialized.Load() {
		return
	}
	ledgerCallsTotal.Add(context.Background(), 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

// SetLedgerRollupLag sets the age of the oldest change that waits for its
// rollups.
func SetLedgerRollupLag(lag time.Duration) { ledgerRollupLag.Store(int64(lag)) }

// RecordLedgerSessionOverLimit counts a session over the size limit of the
// rollups.
func RecordLedgerSessionOverLimit() {
	if ledgerOverLimitTotal != nil {
		ledgerOverLimitTotal.Add(context.Background(), 1)
	}
}

// RecordLedgerSessionGivenUp counts a session whose raw rows went before its
// rollups could be computed a last time.
func RecordLedgerSessionGivenUp() {
	if ledgerGivenUpTotal != nil {
		ledgerGivenUpTotal.Add(context.Background(), 1)
	}
}

// RecordLedgerRuleFailure counts a session that has no insights of a rule, as the
// rule failed.
func RecordLedgerRuleFailure(rule, reason string) {
	if ledgerRuleFailures != nil {
		ledgerRuleFailures.Add(context.Background(), 1, otelmetric.WithAttributes(attribute.String("rule", rule), attribute.String("reason", reason)))
	}
}

// RecordLedgerUnarchived counts calls stored after their day was archived.
func RecordLedgerUnarchived(calls int64) {
	if ledgerUnarchivedTotal != nil {
		ledgerUnarchivedTotal.Add(context.Background(), calls)
	}
}
