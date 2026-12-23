package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

var ledgerCallsTotal otelmetric.Int64Counter

func initLedger(meter failSoftMeter) {
	ledgerCallsTotal, _ = meter.Int64Counter("aistudio_ledger_calls_total",
		otelmetric.WithDescription("Coding agent calls handed to the context ledger on this gateway, by outcome (recorded, not_covered, too_large, queue_full, sink_full, error), and recorded calls whose rows were given up before the hub had them (not_delivered)"),
	)
}

// RecordLedgerCall counts a call by what became of its ledger rows.
func RecordLedgerCall(outcome string) {
	if !initialized.Load() {
		return
	}
	ledgerCallsTotal.Add(context.Background(), 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}
