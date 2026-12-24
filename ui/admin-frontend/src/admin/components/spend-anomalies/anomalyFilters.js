// The admin Spend anomalies page's URL state (sessionFilters.js pattern):
// the tab, the list filters, the sort, the page and the anomaly open in the
// drawer. Only ids, dates and fixed values go into the URL; anything
// malformed in a hand-edited link is dropped.

export const TABS = ["anomalies", "mutes", "settings"];
export const DEFAULT_SORT = "-opened_at";
export const SORT_FIELDS = ["opened_at", "updated_at", "window_start", "excess"];
export const PAGE_SIZE = 25;

export const STATUSES = ["open", "acknowledged", "expected", "resolved"];
export const SEVERITIES = ["medium", "high", "critical"];
export const TYPES = ["hourly", "daily", "early_signal", "new_spender"];
export const SCOPE_TYPES = ["app", "llm", "team", "org"];

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const ID = /^[1-9]\d*$/;
// An agent type id as the API takes it; anything else would be a 400.
const AGENT_TYPE_ID = /^[A-Za-z0-9_.:-]{1,255}$/;

/** Every field present, "" when unset. */
export const emptyFilters = () => ({
  tab: "anomalies",
  status: "",
  severity: "",
  type: "",
  scopeType: "",
  scopeId: "",
  projectId: "",
  agentTypeId: "",
  from: "",
  to: "",
  sort: DEFAULT_SORT,
  page: 1,
  anomaly: "",
});

/**
 * Reads the page state from the URL. teamScope is false in the Community
 * Edition, where a Team filter is dropped (AC8).
 */
export const filtersFromSearchParams = (sp, { teamScope = true } = {}) => {
  const f = emptyFilters();
  const get = (k) => (sp.get(k) || "").trim();
  const oneOf = (k, values) => (values.includes(get(k)) ? get(k) : "");
  f.tab = oneOf("tab", TABS) || "anomalies";
  f.status = oneOf("status", STATUSES);
  f.severity = oneOf("severity", SEVERITIES);
  f.type = oneOf("type", TYPES);
  f.scopeType = oneOf("scope_type", SCOPE_TYPES);
  if (f.scopeType === "team" && !teamScope) f.scopeType = "";
  if (f.scopeType && f.scopeType !== "org" && ID.test(get("scope_id"))) f.scopeId = get("scope_id");
  if (ID.test(get("project_id"))) f.projectId = get("project_id");
  if (AGENT_TYPE_ID.test(get("agent_type_id"))) f.agentTypeId = get("agent_type_id");
  if (DATE.test(get("from"))) f.from = get("from");
  if (DATE.test(get("to"))) f.to = get("to");
  const sort = get("sort");
  if (SORT_FIELDS.includes(sort.replace(/^-/, ""))) f.sort = sort;
  if (ID.test(get("page"))) f.page = Number(get("page"));
  if (ID.test(get("anomaly"))) f.anomaly = get("anomaly");
  return f;
};

/** Writes the page state, leaving defaults out so links stay short. */
export const filtersToSearchParams = (f) => {
  const sp = new URLSearchParams();
  if (f.tab && f.tab !== "anomalies") sp.set("tab", f.tab);
  if (f.status) sp.set("status", f.status);
  if (f.severity) sp.set("severity", f.severity);
  if (f.type) sp.set("type", f.type);
  if (f.scopeType) sp.set("scope_type", f.scopeType);
  if (f.scopeType && f.scopeId) sp.set("scope_id", f.scopeId);
  if (f.projectId) sp.set("project_id", f.projectId);
  if (f.agentTypeId) sp.set("agent_type_id", f.agentTypeId);
  if (f.from) sp.set("from", f.from);
  if (f.to) sp.set("to", f.to);
  if (f.sort && f.sort !== DEFAULT_SORT) sp.set("sort", f.sort);
  if (f.page > 1) sp.set("page", String(f.page));
  if (f.anomaly) sp.set("anomaly", f.anomaly);
  return sp;
};

/**
 * The GET /spend-anomalies params. Dates are UTC days, as the detector's
 * windows are: from is the start of its day, to the end of its day.
 */
export const toListParams = (f) => {
  const params = { sort: f.sort || DEFAULT_SORT, page: f.page || 1, page_size: PAGE_SIZE };
  if (f.status) params.status = f.status;
  if (f.severity) params.severity = f.severity;
  if (f.type) params.type = f.type;
  if (f.scopeType) params.scope_type = f.scopeType;
  if (f.scopeType && f.scopeId) params.scope_id = Number(f.scopeId);
  if (f.projectId) params.project_id = Number(f.projectId);
  if (f.agentTypeId) params.agent_type_id = f.agentTypeId;
  if (f.from) params.from = `${f.from}T00:00:00Z`;
  if (f.to) {
    const end = new Date(`${f.to}T00:00:00Z`);
    end.setUTCDate(end.getUTCDate() + 1);
    params.to = end.toISOString().replace(".000Z", "Z");
  }
  return params;
};

/** Whether any list filter (not the tab, sort, page or drawer) is set. */
export const hasListFilters = (f) =>
  Boolean(f.status || f.severity || f.type || f.scopeType || f.projectId || f.agentTypeId || f.from || f.to);
