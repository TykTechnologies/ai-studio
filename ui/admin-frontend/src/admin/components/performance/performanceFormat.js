// Shared formatting, labels and rules for the LLM performance views
// (TAS-135): the provider page (LP8), the model page (LP9), router targets
// and the Dashboard panel (LP10). Labels and tooltips follow the DESIGN
// Definitions table.

export const PERCENTILES = [50, 90, 95, 99];
export const DEFAULT_PERCENTILE = 95;

// METRICS maps the API's metric keys to their label, tooltip (the
// definition), whether they count streaming requests only, the formatter
// kind and which direction is better.
export const METRICS = {
  ttft: {
    label: "Time to first token (TTFT)",
    short: "TTFT",
    tooltip:
      "Gateway receives the request → gateway sends the first content chunk to the caller (reasoning counts).",
    streamingOnly: true,
    kind: "latency",
    better: "lower",
  },
  first_answer: {
    label: "Time to first answer token",
    short: "First answer token",
    tooltip:
      "As TTFT, but for the first non-reasoning text or tool-call chunk. Equals TTFT for models that don't stream reasoning.",
    streamingOnly: true,
    kind: "latency",
    better: "lower",
  },
  provider_ttft: {
    label: "Provider TTFT",
    short: "Provider TTFT",
    tooltip: "Gateway sends the upstream request → first content chunk arrives from the provider.",
    streamingOnly: true,
    kind: "latency",
    better: "lower",
  },
  output_speed: {
    label: "Output speed (tokens/sec)",
    short: "Output speed",
    tooltip:
      "Output tokens after the first ÷ time from first to last token. Requests with fewer than 10 output tokens are left out.",
    streamingOnly: true,
    kind: "speed",
    better: "higher",
  },
  end_to_end: {
    label: "End-to-end latency",
    short: "End-to-end",
    tooltip: "Gateway receives the request → response complete.",
    streamingOnly: false,
    kind: "latency",
    better: "lower",
  },
  gateway_overhead: {
    label: "Gateway overhead",
    short: "Gateway overhead",
    tooltip:
      "End-to-end minus provider time, split into auth & plugins (pre_auth, auth, post_auth), request filters & guardrails, translate (where applicable), and response filter hold.",
    streamingOnly: false,
    kind: "latency",
    better: "lower",
  },
  error_rate: {
    label: "Error rate",
    short: "Error rate",
    tooltip:
      "Share of attempts served by this LLM that ended with a provider error (status ≥ 400 or upstream timeout). 429 rate and timeout rate are shown separately. Gateway refusals (auth, budget, gateway rate limit, filter block) are not provider errors. Failover attempts count against the LLM that served them.",
    streamingOnly: false,
    kind: "rate",
    better: "lower",
  },
};

// tooltipFor is a metric's definition; the output-speed cutoff comes from
// the window (PERFORMANCE_MIN_OUTPUT_TOKENS) when the API sends it.
export const tooltipFor = (key, w) => {
  const t = METRICS[key]?.tooltip || "";
  const n = w?.min_output_tokens;
  return key === "output_speed" && n > 0 ? t.replace("fewer than 10 output", `fewer than ${n} output`) : t;
};

// hasTraffic: a window with chat records or proxy log attempts. A window
// where every attempt failed has attempts but no requests, and its error
// rate must show.
export const hasTraffic = (stats) => Boolean(stats && (stats.requests > 0 || stats.attempts > 0));

// PERFORMANCE_ANCHOR is the id of the Performance section on the provider
// page; llmPerformancePath opens the page on it.
export const PERFORMANCE_ANCHOR = "performance";
export const llmPerformancePath = (llmId) => `/admin/llms/${llmId}#${PERFORMANCE_ANCHOR}`;

export const STREAMING_ONLY_CAPTION = "Streaming requests only";
export const NO_STREAMING_TEXT = "No streaming requests in this period";
export const NO_REQUESTS_TEXT = "No requests in this period";
export const NO_TIMINGS_TEXT = "No gateway phase timings in this period";

export const notEnoughDataText = (n) => `Not enough data (n = ${formatCount(n)})`;
export const retentionNoteText = (days) => `Performance data is kept for ${days} days`;
export const recordedFromText = (date) => `TTFT and output speed are recorded from ${formatDate(date)}`;

const isNum = (v) => typeof v === "number" && Number.isFinite(v);

// formatLatency: under 1 s as whole ms ("840 ms"), otherwise seconds with
// two decimals ("2.35 s").
export const formatLatency = (ms) => {
  if (!isNum(ms)) return "–";
  const rounded = Math.round(ms);
  if (rounded < 1000) return `${rounded} ms`;
  return `${(ms / 1000).toFixed(2)} s`;
};

// formatSpeed: whole tokens/sec.
export const formatSpeed = (tps) => (isNum(tps) ? `${Math.round(tps)} tokens/sec` : "–");

// formatRate: a 0..1 rate as % with one decimal.
export const formatRate = (r) => (isNum(r) ? `${(r * 100).toFixed(1)}%` : "–");

export const formatCount = (n) => (isNum(n) ? n.toLocaleString("en-US") : "0");

export const formatMetric = (kind, v) => {
  switch (kind) {
    case "speed":
      return formatSpeed(v);
    case "rate":
      return formatRate(v);
    case "count":
      return formatCount(v);
    default:
      return formatLatency(v);
  }
};

export const formatDate = (iso) => {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  return d.toISOString().split("T")[0];
};

// previousChange compares a current and a previous value: null (hidden)
// without both or with a zero previous value; otherwise the rounded
// percentage, its arrow and whether it is worse (better: "lower",
// "higher", or null for neutral counts).
export const previousChange = (current, previous, better) => {
  if (!isNum(current) || !isNum(previous) || previous === 0) return null;
  const pct = ((current - previous) / previous) * 100;
  const rounded = Math.round(Math.abs(pct));
  if (rounded === 0) return { text: "0%", arrow: "", tone: "neutral" };
  const up = pct > 0;
  let tone = "neutral";
  if (better === "lower") tone = up ? "worse" : "better";
  if (better === "higher") tone = up ? "better" : "worse";
  return { text: `${up ? "▲" : "▼"} ${rounded}%`, arrow: up ? "▲" : "▼", tone };
};

// dateDaysAgo is the YYYY-MM-DD date days before today (UTC).
export const dateDaysAgo = (days, now = new Date()) => {
  const d = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()));
  d.setUTCDate(d.getUTCDate() - days);
  return d.toISOString().split("T")[0];
};

// clampDateRange keeps a YYYY-MM-DD range within retention (the oldest
// selectable date is today minus retention days) and not after today.
export const clampDateRange = (start, end, retentionDays, now = new Date()) => {
  const min = dateDaysAgo(retentionDays, now);
  const max = dateDaysAgo(0, now);
  const clamp = (v) => (v < min ? min : v > max ? max : v);
  return { start: clamp(start || min), end: clamp(end || max), min, max };
};
