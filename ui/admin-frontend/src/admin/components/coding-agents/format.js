// Text shared by the coding session pages and the proxy logs.

export const UNKNOWN_USER = "Unknown user";

// Calls whose user is not known share a session when they send the same id.
export const UNKNOWN_USER_HINT =
  "These calls named no Studio user. The session may be more than one person's.";

export const SOURCE_LABELS = {
  registry: "Set on the agent",
  token: "From the token",
  declared: "Declared by the client",
  detected: "Detected from the request",
};

// An agent version the catalog does not accept.
export const VERSION_FLAG_LABELS = { below_min: "Version too old", blocked: "Version blocked" };

// A call whose project expects other agent types.
export const TYPE_MISMATCH_LABELS = { unexpected: "Not expected by the project", unknown: "No agent type" };

export const formatMoney = (amount, currency) => {
  const n = Number(amount) || 0;
  const code = currency || "USD";
  const digits = n > 0 && n < 0.01 ? 4 : 2;
  try {
    return new Intl.NumberFormat(undefined, {
      style: "currency",
      currency: code,
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    }).format(n);
  } catch (e) {
    return `${n.toFixed(4)} ${code}`;
  }
};

// Usage has one entry per currency: costs are listed, counts added up.
export const usageCost = (usage) =>
  (usage || []).map((u) => formatMoney(u.cost, u.currency)).join(" + ") || formatMoney(0);

export const usageSum = (usage, field) => (usage || []).reduce((sum, u) => sum + (Number(u[field]) || 0), 0);

export const agentTypeName = (id, catalog = []) => (id ? catalog.find((t) => t.id === id)?.name || id : "Unknown");

export const formatTime = (t) => (t ? new Date(t).toLocaleString() : "–");

export const daysAgo = (n) => new Date(Date.now() - n * 24 * 60 * 60 * 1000).toISOString().split("T")[0];

export const apiError = (err, fallback) => err?.response?.data?.errors?.[0]?.detail || fallback;
