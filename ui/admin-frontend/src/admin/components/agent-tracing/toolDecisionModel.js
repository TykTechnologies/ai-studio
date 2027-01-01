import { outcomeLabel } from "../coding-agents/toolDecisionText";

// Where the decisions of tool rules go in a trace (TAS-138). The server says
// how near each could be placed; nothing is placed by its time.

export const MATCH_TEXT = {
  step: "Exact step: same tool call ID",
  turn: "Same turn: the step is not known",
  session: "Same coding session only: the step and the turn are not known",
};

export const indexDecisions = ({ data = [], has_more: hasMore = false } = {}) => {
  const byStep = new Map();
  const byTurn = new Map();
  const add = (map, key, d) => map.set(key, [...(map.get(key) || []), d]);
  for (const d of data) {
    if (d.match === "step") add(byStep, d.span_id, d);
    if (d.match === "turn") add(byTurn, d.trace_id, d);
  }
  return { all: data, hasMore, byStep, byTurn, failed: false };
};

export const NO_DECISIONS = indexDecisions();

/** "Deny", or "2 × Deny, Would ask". */
export const decisionsText = (decisions) => {
  const counts = new Map();
  for (const d of decisions) counts.set(outcomeLabel(d), (counts.get(outcomeLabel(d)) || 0) + 1);
  return [...counts].map(([label, n]) => (n > 1 ? `${n} × ${label}` : label)).join(", ");
};

/** The turns (timelineModel's turnWindows) that have decisions. */
export const decisionSegments = (windows, byTurn) =>
  windows.map((w, index) => ({ ...w, index, decisions: byTurn.get(w.traceId) })).filter((w) => w.decisions);
