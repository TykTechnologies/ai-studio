// Links from coding sessions to agent traces (TAS-156, Enterprise).

// The trace page, open at one step.
export const tracePath = (traceSessionId, spanId) =>
  `/admin/agent-sessions/${encodeURIComponent(traceSessionId)}?${new URLSearchParams({ span: spanId })}`;

// Why a call has no trace. unavailable is also the answer when the server does
// not know why, so it must not claim that a trace expired or was erased.
const CALL_REASONS = {
  not_traced: { label: "Not traced", text: "Not traced: agent tracing did not record the call." },
  expired: { label: "No longer kept", text: "No longer kept: the call is older than traces are kept." },
  unavailable: { label: "Not found", text: "Not found: no trace was found for the call. A recent call can take a minute to appear." },
};
export const callReason = (reason) => CALL_REASONS[reason] || CALL_REASONS.unavailable;

const SESSION_REASONS = {
  tracing_off: "Agent tracing is off.",
  not_traced: "This session was not traced.",
  expired: "This session is older than traces are kept.",
  unavailable: "No trace found for this session. A recent call can take a minute to appear.",
};
export const sessionReason = (reason) => SESSION_REASONS[reason] || SESSION_REASONS.unavailable;
