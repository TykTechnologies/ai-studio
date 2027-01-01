// What a decision of a tool rule says, for the decision log and the agent traces.

export const DECISION_OUTCOMES = { allow: "Allow", deny: "Deny", ask: "Ask", none: "No rule decided" };

const GAP_TEXT = {
  not_evaluable: "The rules could not check this call in full.",
  rollback: "The machine had an older copy of the rules, so it used those installed with it.",
};
// A client chooses the name, which can be one that every object has.
export const gapText = (gap) => (Object.hasOwn(GAP_TEXT, gap) ? GAP_TEXT[gap] : `Not fully checked: ${gap}`);

const COLORS = { allow: "success", deny: "error", ask: "warning" };
export const outcomeColor = (d) => (d.mode !== "log_only" && COLORS[d.outcome]) || "default";

export const outcomeLabel = (d) => {
  if (!d.outcome) return "No rule decided";
  return d.mode === "log_only" ? `Would ${d.outcome}` : DECISION_OUTCOMES[d.outcome] || d.outcome;
};

export const LOG_ONLY_TEXT = "Log only: nothing was applied.";
