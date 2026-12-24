package metrics

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

var (
	ledgerCallsTotal     otelmetric.Int64Counter
	ledgerOverLimitTotal otelmetric.Int64Counter
	ledgerGivenUpTotal   otelmetric.Int64Counter
	ledgerRollupLag      atomic.Int64 // time.Duration
)

func initLedger(meter failSoftMeter) {
	ledgerCallsTotal, _ = meter.Int64Counter("aistudio_ledger_calls_total",
		otelmetric.WithDescription("Coding agent calls handed to the context ledger on this gateway, by outcome (recorded, not_covered, too_large, queue_full, sink_full, error), and recorded calls whose rows were given up before the hub had them (not_delivered)"),
	)
	ledgerOverLimitTotal, _ = meter.Int64Counter("aistudio_ledger_sessions_over_limit_total",
		otelmetric.WithDescription("Coding agent sessions over the size limit of the context ledger's rollups. Their later calls are counted without a breakdown. A session can count more than once"),
	)
	ledgerGivenUpTotal, _ = meter.Int64Counter("aistudio_ledger_sessions_given_up_total",
		otelmetric.WithDescription("Coding agent sessions whose context ledger rollups could not be computed for days until their raw rows expired. They stay as last computed"),
	)
	_, _ = meter.Float64ObservableGauge("aistudio_ledger_rollup_lag_seconds",
		otelmetric.WithDescription("Age of the oldest change to a coding agent session that is not in the context ledger's rollups yet; 0 on a replica that does not lead. A few minutes are normal"),
		otelmetric.WithFloat64Callback(func(_ context.Context, o otelmetric.Float64Observer) error {
			o.Observe(time.Duration(ledgerRollupLag.Load()).Seconds())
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
