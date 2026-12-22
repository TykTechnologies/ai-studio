package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Coding agents' session headers (pkg/agentident) that could not be used.
var agentHeadersInvalidTotal otelmetric.Int64Counter

func initAgentIdent(meter failSoftMeter) {
	agentHeadersInvalidTotal, _ = meter.Int64Counter("aistudio_agent_headers_invalid_total",
		otelmetric.WithDescription("Session headers of a recognised coding agent that were malformed and ignored, by agent type and header"),
	)
}

// RecordAgentHeaderInvalid counts one malformed session header. Both labels
// come from fixed lists, never from the request.
func RecordAgentHeaderInvalid(ctx context.Context, agentType, header string) {
	if !initialized.Load() {
		return
	}
	agentHeadersInvalidTotal.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("agent_type", agentType),
		attribute.String("header", header),
	))
}
