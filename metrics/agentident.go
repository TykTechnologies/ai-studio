package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Coding agents' session headers (pkg/agentident) that could not be used.
var agentHeadersInvalidTotal otelmetric.Int64Counter

// Sessions left out of the session list by a database error.
var agentSessionsNotRecordedTotal otelmetric.Int64Counter

func initAgentIdent(meter failSoftMeter) {
	agentHeadersInvalidTotal, _ = meter.Int64Counter("aistudio_agent_headers_invalid_total",
		otelmetric.WithDescription("Session headers of a recognised coding agent that were malformed and ignored, by agent type and header"),
	)
	agentSessionsNotRecordedTotal, _ = meter.Int64Counter("aistudio_agent_sessions_not_recorded_total",
		otelmetric.WithDescription("Agent sessions whose session row could not be written after retries; their usage is recorded"),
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

// RecordAgentSessionsNotRecorded counts sessions whose row could not be
// written.
func RecordAgentSessionsNotRecorded(ctx context.Context, sessions int) {
	if !initialized.Load() || sessions == 0 {
		return
	}
	agentSessionsNotRecordedTotal.Add(ctx, int64(sessions))
}
