// What the context ledger knows of coding sessions (TAS-105, Enterprise). It
// has no breakdown of a call it does not cover: such a call is counted, never
// shown as 0 tokens or as free.

const SUMMED = [
  "blocks",
  "bytes",
  "uncached_tokens",
  "cache_read_tokens",
  "cache_write_tokens",
  "output_tokens",
  "carried_tokens",
  "apportioned_tokens",
  "cost",
  "carried_cost",
];

/**
 * The usage rows by category and currency, or also by tool, those that cost
 * most first. share is the part of all costs in the row's currency, null when
 * they are 0.
 */
export const groupUsage = (usage, byTool) => {
  const groups = new Map();
  const totals = {};
  usage.forEach((u) => {
    const tool = byTool ? u.tool : "";
    const key = JSON.stringify([u.category_id, tool, u.currency]);
    if (!groups.has(key)) {
      groups.set(key, {
        key,
        category_name: u.category_name || u.category || `Category ${u.category_id}`,
        tool,
        currency: u.currency,
        ...Object.fromEntries(SUMMED.map((f) => [f, 0])),
      });
    }
    const group = groups.get(key);
    SUMMED.forEach((f) => {
      group[f] += Number(u[f]) || 0;
    });
    totals[u.currency] = (totals[u.currency] || 0) + (Number(u.cost) || 0);
  });
  return [...groups.values()]
    .map((g) => ({
      ...g,
      input_tokens: g.uncached_tokens + g.cache_read_tokens + g.cache_write_tokens,
      share: totals[g.currency] > 0 ? g.cost / totals[g.currency] : null,
    }))
    .sort((a, b) => a.currency.localeCompare(b.currency) || b.cost - a.cost || b.input_tokens - a.input_tokens);
};

/**
 * The rows of GET /analytics/ledger, one per currency, in its order. A row
 * without any covered call has no usage: its cost is not known (null).
 */
export const totalsRows = (data) => {
  const totals = {};
  data.forEach((r) =>
    r.usage.forEach((u) => {
      totals[u.currency] = (totals[u.currency] || 0) + u.cost;
    }),
  );
  return data.flatMap(({ usage, ...row }) =>
    usage.length === 0
      ? [{ ...row, id: row.key, key: JSON.stringify([row.key]), cost: null, share: null }]
      : usage.map((u) => ({
          ...row,
          ...u,
          id: row.key,
          key: JSON.stringify([row.key, u.currency]),
          input_tokens: u.uncached_tokens + u.cache_read_tokens + u.cache_write_tokens,
          share: totals[u.currency] > 0 ? u.cost / totals[u.currency] : null,
        })),
  );
};

export const ESTIMATED_TEXT = "~ marks numbers that are partly estimated: the vendor counts tokens for a call, not for each part of its context.";

const n = (value) => Number(value).toLocaleString();

/**
 * How many of the calls the ledger covers, or null when it covers all.
 */
export const coverageText = ({ calls, covered_calls: covered }) => {
  if (covered >= calls) return null;
  const missing = calls - covered;
  return `The context ledger covers ${n(covered)} of ${n(calls)} calls. What the context of the other ${
    missing === 1 ? "call" : n(missing)
  } was made of is not known, so ${missing === 1 ? "it is" : "they are"} not in these numbers.`;
};
