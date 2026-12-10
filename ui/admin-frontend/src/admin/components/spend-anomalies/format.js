// Display helpers for spend anomalies, shared by the admin page and the
// portal view. Amounts arrive in currency units for cost, and in tokens or
// requests otherwise.

export const TYPE_LABELS = {
  hourly: "Hourly",
  daily: "Daily",
  early_signal: "Early signal",
  new_spender: "New spender",
};

export const STATUS_LABELS = {
  open: "Open",
  acknowledged: "Acknowledged",
  expected: "Expected",
  resolved: "Resolved",
};

export const SEVERITY_LABELS = {
  medium: "Medium",
  high: "High",
  critical: "Critical",
};

export const DRIVER_LABELS = {
  volume: "More requests",
  size: "Larger requests",
  mix: "Costlier models",
};

export const SCOPE_LABELS = {
  app: "App",
  team: "Team",
  llm: "LLM",
  org: "Organization",
};

export const RESOLVE_REASON_LABELS = {
  back_in_band: "Back within the expected range",
  projection_not_met: "Day ended below the projection",
  manual: "Resolved by an administrator",
  scope_removed: "Scope deleted",
  edition_changed: "Edition changed",
};

export const label = (labels, value) => labels[value] || value || "—";

// "$12.34" or "EUR 12.34" for cost, "1,234 tokens" or "56 requests"
// otherwise.
export const formatAmount = (metric, currency, value) => {
  if (typeof value !== "number" || Number.isNaN(value)) return "—";
  if (metric === "tokens" || metric === "requests") {
    return `${Math.round(value).toLocaleString("en-US")} ${metric}`;
  }
  const amount = value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  return !currency || currency === "USD" ? `$${amount}` : `${currency} ${amount}`;
};

// "+250%" over the expected amount, or "New activity" for a scope that was
// idle (no deviation).
export const formatDeviation = (anomaly) => {
  const pct = anomaly?.deviation_pct;
  if (anomaly?.new_activity || pct === null || pct === undefined) return "New activity";
  return `${pct >= 0 ? "+" : ""}${Math.round(pct)}%`;
};

// "App: Support bot" (the name snapshot, kept after deletion).
export const formatScope = (anomaly) => {
  if (!anomaly) return "—";
  const kind = label(SCOPE_LABELS, anomaly.scope_type);
  if (anomaly.scope_type === "org") return kind;
  return `${kind}: ${anomaly.scope_name || `#${anomaly.scope_id}`}`;
};

// Open and acknowledged anomalies are still being watched.
export const isOpen = (anomaly) => anomaly?.status === "open" || anomaly?.status === "acknowledged";
