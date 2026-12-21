import pubClient from "../../admin/utils/pubClient";
import { formatCurrencySpend, formatMoney } from "../utils/currency";

export { BINDING_KIND_LABELS } from "../../admin/services/agentIdentityService";

// The portal's My agents routes (znqr.69, api/portal_agent_handlers.go):
// the caller's own agent Apps and their projects' agents, never another
// user's. Not the Managed Agents (agent plugin) routes under /common/agents.

// listMyAgents answers { data, meta, spend_tracked }. filters: scope (own,
// project), project_id, status, agent_type, page, page_size; empty values
// are not sent.
export const listMyAgents = async (filters = {}) => {
  const params = Object.fromEntries(Object.entries(filters).filter(([, v]) => v !== "" && v !== null && v !== undefined));
  return (await pubClient.get("/common/agent-identities", { params })).data;
};

// getMyAgent answers { data, spend_tracked }; a 404 for an agent the caller
// cannot see.
export const getMyAgent = async (id) => (await pubClient.get(`/common/agent-identities/${id}`)).data;

export const errorText = (error, fallback) => error?.response?.data?.errors?.[0]?.detail || fallback;

/**
 * Who owns the agent, in the portal's words: you, its project, or another
 * member of your project (whose name the API does not send).
 */
export const ownerText = (agent) => {
  if (agent.mine) return "You";
  if (agent.owner_type === "project") return agent.project_name ? `Project ${agent.project_name}` : "Another project";
  return "Another project member";
};

/**
 * Spend this period against the allocation: "$3.00 of $20.00 (15%)", "$3.00
 * (no limit)", each currency when the period mixes them, and "—" when spend
 * is not tracked (Community Edition).
 */
export const spendText = (usage, spendTracked) => {
  if (!usage) return "—";
  const mixed = usage.mixed_currency_spend && Object.keys(usage.mixed_currency_spend).length > 0;
  const spent = !spendTracked
    ? "—"
    : mixed
      ? `${formatCurrencySpend(usage.mixed_currency_spend)} (mixed currencies)`
      : formatMoney(Number(usage.current_spend), usage.currency);
  if (usage.monthly_budget === null || usage.monthly_budget === undefined) return `${spent} (no limit)`;
  const pct =
    spendTracked && !mixed && usage.percentage !== null && usage.percentage !== undefined
      ? ` (${Math.round(usage.percentage)}%)`
      : "";
  return `${spent} of ${formatMoney(Number(usage.monthly_budget), usage.currency)}${pct}`;
};

// LAST_SEEN_DAYS is how far back last seen looks (lastSeenDays in the API).
export const LAST_SEEN_DAYS = 90;

/** Last seen: the time of the agent's latest LLM, tool or MCP call in the window. */
export const lastSeenText = (agent) =>
  agent?.last_seen_at ? new Date(agent.last_seen_at).toLocaleString() : `Not in the last ${LAST_SEEN_DAYS} days`;

export const STATUS_OPTIONS = [
  ["active", "Active"],
  ["suspended", "Suspended"],
  ["revoked", "Revoked"],
];
