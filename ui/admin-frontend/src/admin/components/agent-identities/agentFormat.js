// How the Agents list and the agent detail page show money, spend and last
// seen, so the two never disagree (TAS-118).

/** A dollar amount, or "No limit" for an allocation that is not set. */
export const money = (v) => (v === null || v === undefined ? "No limit" : `$${Number(v).toFixed(2)}`);

/** Spend this period, with the share of the allocation when there is one. */
export const spendPercent = (usage) =>
  usage?.percentage !== null && usage?.percentage !== undefined ? ` (${Math.round(usage.percentage)}%)` : "";

/** Last seen: undefined is still loading, null is not in the window. */
export const lastSeenText = (lastSeen, days) =>
  lastSeen === undefined ? "-" : lastSeen ? new Date(lastSeen).toLocaleString() : `Not in the last ${days} days`;
