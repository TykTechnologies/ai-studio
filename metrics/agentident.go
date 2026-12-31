package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
)

// Coding agents' session headers (pkg/agentident) that could not be used.
var agentHeadersInvalidTotal otelmetric.Int64Counter

// Sessions left out of the session list by a database error.
var agentSessionsNotRecordedTotal otelmetric.Int64Counter

// Tokens of calls with a known agent type.
var agentTokensTotal otelmetric.Int64Counter

// Agent types seen in traffic that did not fit in the catalog.
var agentTypesNotListedTotal otelmetric.Int64Counter
var agentTypeCallsDroppedTotal otelmetric.Int64Counter

// Requests a session spend cap was for, but could not be applied to.
var sessionCapSkippedTotal otelmetric.Int64Counter

func initAgentIdent(meter failSoftMeter) {
	sessionCapSkippedTotal, _ = meter.Int64Counter("aistudio_session_cap_skipped_total",
		otelmetric.WithDescription("Requests of a project or agent type with a session spend cap that the cap was not applied to, by reason: no_session (the request names no coding session) or no_user (it has no verified user)"),
	)
	agentHeadersInvalidTotal, _ = meter.Int64Counter("aistudio_agent_headers_invalid_total",
		otelmetric.WithDescription("Session and repository headers that were malformed and ignored, by agent type (none: not a recognised coding agent) and header"),
	)
	agentSessionsNotRecordedTotal, _ = meter.Int64Counter("aistudio_agent_sessions_not_recorded_total",
		otelmetric.WithDescription("Agent sessions whose session row could not be written after retries; their usage is recorded"),
	)
	agentTokensTotal, _ = meter.Int64Counter("aistudio_agent_tokens_total",
		otelmetric.WithDescription("Tokens consumed by calls with a known agent type, by agent type (other for one that is not built in), request class, vendor and token type"),
	)
	agentTypesNotListedTotal, _ = meter.Int64Counter("aistudio_agent_types_not_listed_total",
		otelmetric.WithDescription("Unknown agent types seen in traffic that were not listed as discovered because the list is full"),
	)
	agentTypeCallsDroppedTotal, _ = meter.Int64Counter("aistudio_agent_type_calls_dropped_total",
		otelmetric.WithDescription("Calls left out of the agent type catalog because too many different agent types were seen between two writes; their usage is recorded"),
	)
}

// RecordSessionCapSkipped counts one request that a session spend cap was not
// applied to: reason is no_session or no_user.
func RecordSessionCapSkipped(ctx context.Context, reason string) {
	if !initialized.Load() {
		return
	}
	sessionCapSkippedTotal.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", reason)))
}

// RecordAgentHeaderInvalid counts one malformed session or repository header. Both labels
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

// builtinAgentType reports whether t is one of models.BuiltinAgentTypes, which
// this package cannot import; TestAgentTokenMetric (analytics) fails when one
// is missing. agentident does not detect the last two.
func builtinAgentType(t string) bool {
	return agentident.Detects(t) || t == "grok_build" || t == "generic"
}

// AgentTypeLabel is the agent_type label of RecordAgentHeaderInvalid for a
// header that any client can send: a built-in type, other or none.
func AgentTypeLabel(agentType string) string {
	switch {
	case agentType == "":
		return "none"
	case builtinAgentType(agentType):
		return agentType
	}
	return "other"
}

// RecordAgentTokens counts tokens of a call with a known agent type, of any
// kind of agent. tokenType is as in RecordTokens. An agent type that is not
// built in is counted as other, a request class we don't define as unknown: a
// client can declare any type, and a registered agent's type is free text.
//
// The two labels are on this counter alone, and it has neither App nor model.
// The SDK keeps 2,000 series of a metric and folds the rest into one. Agent
// types, classes and token types make up to 180 series per vendor, which
// leaves room for 11 vendors. On an existing metric they would cost Apps and
// models the series they have. RecordTokens has the tokens per model.
func RecordAgentTokens(ctx context.Context, agentType, requestClass, vendor, tokenType string, count int) {
	if !initialized.Load() || agentType == "" || count == 0 {
		return
	}
	if !builtinAgentType(agentType) {
		agentType = "other"
	}
	if !agentident.KnownClass(requestClass) {
		requestClass = "unknown"
	}
	agentTokensTotal.Add(ctx, int64(count), otelmetric.WithAttributes(
		attribute.String("agent_type", agentType),
		attribute.String("request_class", requestClass),
		attribute.String("vendor", vendor),
		attribute.String("type", tokenType),
	))
}

// RecordAgentTypesNotListed counts unknown agent types the full list of
// discovered ones had no room for. Their names are in the log.
func RecordAgentTypesNotListed(ctx context.Context, types int) {
	if !initialized.Load() || types == 0 {
		return
	}
	agentTypesNotListedTotal.Add(ctx, int64(types))
}

// RecordAgentTypeCallsDropped counts calls the agent type catalog does not
// have, because there was no room to hold them until the next write.
func RecordAgentTypeCallsDropped(ctx context.Context, calls int64) {
	if !initialized.Load() || calls == 0 {
		return
	}
	agentTypeCallsDroppedTotal.Add(ctx, calls)
}
