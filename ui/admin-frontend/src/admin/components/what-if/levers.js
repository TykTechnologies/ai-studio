// The levers of a what-if run, as in services/ledger/whatif.go. fields are their
// parameters; sessionsOnly and periodOnly say where they apply. priced fields are
// chosen from the model prices, by those who may read them. details: it looks at
// single calls, also in a period.
export const LEVERS = [
  {
    id: "unused_mcp_tools",
    name: "Leave out unused MCP tools",
    help: "Without the definitions of MCP tools that no call in the scope used.",
    fields: [],
  },
  {
    id: "truncate_tool_results",
    name: "Shorten long tool results",
    help: "Results longer than the limit are cut. What the agent would do without the rest is not known.",
    sessionsOnly: true,
    fields: [{ name: "max_tokens", label: "Tokens to keep", number: true, initial: "2000" }],
  },
  {
    id: "cache_lifetime",
    name: "Another cache lifetime",
    help: "How long the prompt cache keeps what a call wrote to it.",
    sessionsOnly: true,
    fields: [{ name: "minutes", label: "Lifetime", number: true, initial: "60", options: { 5: "5 minutes", 60: "1 hour" } }],
  },
  {
    id: "model_routing",
    name: "Use another model",
    help: "The same tokens at the list price of another model. Whether its answers would do is not known.",
    fields: [
      { name: "from", label: "Instead of the model", initial: "", priced: true },
      { name: "to_vendor", label: "Vendor", initial: "", priced: true },
      { name: "to_model", label: "Model", initial: "", priced: true },
    ],
  },
  {
    id: "budget",
    name: "Stop at a budget",
    help: "No more calls once they have cost the amount, in each UTC day or month.",
    periodOnly: true,
    fields: [
      { name: "amount", label: "Amount", number: true, initial: "" },
      { name: "per", label: "For each", initial: "day", options: { day: "Day", month: "Month" } },
    ],
  },
  {
    id: "tool_rule",
    name: "Try a tool rule",
    help: "Lists the recorded tool calls that a rule of a policy matches. Costs are not calculated.",
    details: true,
    fields: [
      { name: "rule", label: "Rule", initial: "", hint: "Such as mcp:jira/delete_*, shell:git push*, read:**/.env or write:/etc/**" },
      { name: "outcome", label: "Outcome", initial: "deny", options: { deny: "Deny", ask: "Ask" } },
    ],
  },
  { id: "compression", name: "Compress the context", help: "Not available yet.", unavailable: true, fields: [] },
];

/** Whether a tool rule is about commands or files, which only captured content has. */
export const readsContent = (rule) => /^\s*(shell|read|write)\s*:/i.test(rule);

/** Whether a tool rule is about files. */
export const aboutFiles = (rule) => /^\s*(read|write)\s*:/i.test(rule);

export const leverOf = (id) => LEVERS.find((l) => l.id === id) || { id, name: id, fields: [] };

/** A lever with its parameters, such as "Stop at a budget (Amount: 5, For each: Day)". */
export const leverText = ({ id, params }) => {
  const lever = leverOf(id);
  const values = lever.fields
    .filter((f) => params?.[f.name] !== undefined)
    .map((f) => `${f.label}: ${f.options?.[params[f.name]] || params[f.name]}`);
  return values.length > 0 ? `${lever.name} (${values.join(", ")})` : lever.name;
};

/** Why a lever was not applied, or why calls are in no figure. */
const REASONS = {
  not_available: "This version cannot calculate it yet.",
  needs_sessions: "It needs the details of single calls. Choose sessions instead of a period.",
  needs_period: "It needs a period instead of sessions.",
  no_calls: "There are no covered calls to calculate with.",
  model_not_used: "No calls of that model in this scope.",
  no_mcp_tools: "These calls had no MCP tools.",
  cache_split:
    "The model has different prices for keeping the prompt cache for a short and a long time. The breakdown of some of these calls was made by an older version, which did not save how much they wrote for each.",
  no_price: "The model prices do not have all that is needed.",
  no_cache_lifetime: "No call wrote to a cache whose lifetime can be chosen.",
  raw_expired: "The details of the calls are no longer kept.",
  too_many_tools: "There are too many tools to tell which were not used.",
  session_gone: "The breakdown of the session is gone.",
  currency: "The cost is in another currency.",
  row_limit: "There are more calls than one calculation looks at. Choose a shorter period or fewer sessions.",
  time_limit: "It took too long to look at all calls. Choose a shorter period or fewer sessions.",
};
export const reasonText = (reason, params) =>
  reason === "model_not_used" && params?.from ? `No calls of the model ${params.from} in this scope.` : REASONS[reason] || reason;

/**
 * Why a rule was not checked for a call: what is missing here, and what happens to
 * such a call with a normal and with a fail-closed deny rule. known: the hook on the
 * developer's machine has what is missing.
 */
const UNCHECKED = {
  input_not_captured: { why: "What the call does was not captured.", known: true },
  input_truncated: { why: "Only a part of what the call does was captured.", known: true },
  input_redacted: { why: "Parts of what the call does were removed from the captured content.", known: true },
  place_unknown: { why: "It depends on the folder or the operating system, which are not recorded.", known: true },
  calls_inside: { why: "The call runs code that can use other tools. Which ones is not recorded.", known: true },
  hook_undecided: { why: "The rule cannot be decided for what the call does, also not on the developer's machine." },
  no_hook: { why: "The agent has no hook that checks this call.", unseen: true },
  agent_unknown: { why: "The call does not say which agent made it.", someAgent: true },
};
export const uncheckedText = (reason) => {
  const { why, known, unseen, someAgent } = UNCHECKED[reason] || { why: reason };
  if (unseen) return { why, normal: "Not blocked", closed: "Not blocked" };
  if (someAgent) return { why, normal: "Not known. Without a hook: not blocked", closed: "Not known. Without a hook: not blocked" };
  return known
    ? { why, normal: "Checked on the developer's machine. If that is not possible: not blocked", closed: "Checked on the developer's machine. If that is not possible: blocked" }
    : { why, normal: "Not blocked", closed: "Blocked" };
};

/** The data a lever is calculated from, or would need. */
const LEVELS = {
  rollup: "the summaries of sessions and days",
  ledger: "the detailed records of each call",
  payload: "the recorded content of the requests",
};
export const levelText = (level) => LEVELS[level] || level;
