import { outcomeLabel } from "../coding-agents/toolDecisionText";

// Where the decisions of tool rules go in a trace (TAS-138). The server says
// how near each could be placed; nothing is placed by its time.

export const MATCH_TEXT = {
  step: "Exact step: same tool call ID",
  turn: "Same turn: the step is not known",
  session: "Same coding session only: the step and the turn are not known",
};

// Why a trace has none. Nothing here may say that tool rules decided nothing. An
// agent that is not a coding agent (no_coding_session) has none to expect.
export const MISSING_TEXT = {
  no_user:
    "Decisions of tool rules cannot be matched to this trace, as its model calls name no signed-in user. That is usually so when the agent uses an App key instead of the developer's sign-in.",
  not_found:
    "No decisions of tool rules were matched to this trace. Only calls that a rule denied or asked about, or would have, are shown here. They only match if the developer signed in to the agent through AI Studio and its model calls used the same App.",
};

export const indexDecisions = ({ data = [], has_more: hasMore = false, missing_reason: missing = null } = {}) => {
  const byStep = new Map();
  const byTurn = new Map();
  const add = (map, key, d) => map.set(key, [...(map.get(key) || []), d]);
  for (const d of data) {
    if (d.match === "step") add(byStep, d.span_id, d);
    if (d.match === "turn") add(byTurn, d.trace_id, d);
  }
  return { all: data, hasMore, byStep, byTurn, missing, failed: false };
};

export const NO_DECISIONS = indexDecisions();

/** "Deny", or "2 × Deny, Would ask". */
export const decisionsText = (decisions) => {
  const counts = new Map();
  for (const d of decisions) counts.set(outcomeLabel(d), (counts.get(outcomeLabel(d)) || 0) + 1);
  return [...counts].map(([label, n]) => (n > 1 ? `${n} × ${label}` : label)).join(", ");
};

/** The turns (timelineModel's turnWindows) that have decisions, numbered as in the transcript. */
export const decisionSegments = (windows, byTurn, traces = []) => {
  const numbers = new Map(traces.map((t) => [t.trace_id, t.turn_index]));
  return windows
    .map((w, i) => ({ ...w, index: numbers.get(w.traceId) ?? i, decisions: byTurn.get(w.traceId) }))
    .filter((w) => w.decisions);
};
