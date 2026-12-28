import apiClient from "../utils/apiClient";

// Agent identities (TAS-118): agent Apps (GET /apps?kind=agent), their
// status and identity bindings, and the per-App analytics the detail page
// shows. Not the Managed Agents plugin feature (agentService.js).

export const AGENT_STATUSES = ["active", "suspended", "revoked"];
// The status an agent is listed under while it waits for an administrator
// (awaiting_approval on the App), whatever its agent_status says.
export const AWAITING_APPROVAL = "awaiting_approval";
export const AWAITING_APPROVAL_LABEL = "Awaiting approval";
export const ASSURANCE_LEVELS = ["key", "jwt", "delegated", "attested"];

// The status actions and the status each one leads to (POST /apps/:id/<action>).
export const STATUS_ACTIONS = {
  suspend: "suspended",
  reactivate: "active",
  revoke: "revoked",
};

// Binding kinds the editor can add. The Community Edition binds the App's
// key only; token_client has its own panel on the App page.
export const CE_BINDING_KINDS = ["key"];
export const ENTERPRISE_BINDING_KINDS = ["key", "oauth_client", "token_subject", "entra_agent", "cimd", "spiffe"];
export const ISSUER_BINDING_KINDS = ["token_subject", "entra_agent"];

export const BINDING_KIND_LABELS = {
  key: "API key",
  token_client: "Token client",
  token_subject: "Token subject",
  entra_agent: "Entra agent ID",
  oauth_client: "OAuth client",
  cimd: "Client metadata URL",
  spiffe: "SPIFFE ID",
};

/** One page of agent Apps: { data, totalCount, totalPages }. */
export const listAgentApps = async (params) => {
  const response = await apiClient.get("/apps", { params: { ...params, kind: "agent" } });
  return {
    data: response.data?.data || [],
    totalCount: parseInt(response.headers?.["x-total-count"] || "0", 10),
    totalPages: parseInt(response.headers?.["x-total-pages"] || "0", 10),
  };
};

export const getAgentApp = async (id) => (await apiClient.get(`/apps/${id}`)).data.data;

/** Changes an agent App's own fields (agent_type, min_assurance, may_assert_subject, assert_subject_pattern); returns the updated App. */
export const updateAgent = async (id, attributes) =>
  (await apiClient.patch(`/apps/${id}`, { data: { type: "apps", attributes } })).data.data;

/**
 * Suspend, reactivate or revoke an agent App; returns the updated App and
 * the warnings (its Tyk keys that Tyk has not confirmed to be off).
 */
export const setAgentStatus = async (id, action) => {
  if (!STATUS_ACTIONS[action]) throw new Error(`unknown agent action ${action}`);
  const { data, warnings = [] } = (await apiClient.post(`/apps/${id}/${action}`)).data;
  return { app: data, warnings };
};

/** Approves an agent whose generated key awaits approval: the key is switched on. */
export const approveAgentKey = (id) => apiClient.post(`/apps/${id}/activate-credential`);

/**
 * What identifies an App: its identity bindings. Its own key identifies it
 * without one: unless a key binding is stored, it comes first, as
 * { kind: "key", own_key: true, assurance_levels, switched_off }, with no id
 * to remove.
 */
export const listBindings = async (id) => {
  const { data, own_key: ownKey } = (await apiClient.get(`/apps/${id}/bindings`)).data || {};
  const bindings = data || [];
  if (!ownKey || bindings.some((b) => b.kind === "key")) return bindings;
  return [{ ...ownKey, kind: "key", own_key: true }, ...bindings];
};

export const createBinding = async (id, binding) => (await apiClient.post(`/apps/${id}/bindings`, binding)).data;

export const deleteBinding = (id, bindingId) => apiClient.delete(`/apps/${id}/bindings/${bindingId}`);

/** The App's spend this budget period and its allocation (budget). */
export const getBudgetUsage = async (id) =>
  (await apiClient.get("/analytics/budget-usage-for-app", { params: { app_id: id } })).data;

// How far back "last seen" looks (the API's window, lastSeenDays).
export const LAST_SEEN_DAYS = 90;

/**
 * When the App was last seen in the last LAST_SEEN_DAYS days (its newest
 * LLM call, or MCP call through a Tyk Gateway; calls to Studio's tools and
 * data sources do not count), or null: the figure the agents list shows, read
 * from the same endpoint (getAppActivity).
 */
export const getLastSeen = async (id) => {
  const { byId } = await getAppActivity([id]);
  return byId[String(id)]?.last_seen || null;
};

/**
 * One page of agents' spend this period, allocation and last seen, in one
 * call: { byId: { [appId]: row }, lastSeenShown }. Apps the caller may not
 * see are absent.
 */
export const getAppActivity = async (ids) => {
  if (!ids.length) return { byId: {}, lastSeenShown: false };
  const response = await apiClient.get("/analytics/app-activity", { params: { app_ids: ids.join(",") } });
  const rows = response.data?.data || [];
  return {
    byId: Object.fromEntries(rows.map((r) => [String(r.app_id), r])),
    lastSeenShown: !!response.data?.last_seen_shown,
  };
};

/** The API's error detail, else the fallback. */
export const errorDetail = (error, fallback) =>
  error?.response?.data?.errors?.[0]?.detail || fallback;

/** What the API says is wrong with one field ("" when the error is not about it). */
export const fieldErrorDetail = (error, field) =>
  error?.response?.data?.errors?.find((e) => e?.source?.pointer === `/data/attributes/${field}`)?.detail || "";

/**
 * What an agent of the App, acting for the user, may reach (TAS-84
 * znqr.25): { unrestricted, linked, agent_off, permissions: [{ kind, id, name,
 * entitled, effective, reason }] }.
 */
export const getEffectivePermissions = async (id, userId) =>
  (await apiClient.get(`/apps/${id}/effective-permissions`, { params: { user_id: userId } })).data.data;

export const RESOURCE_KIND_LABELS = {
  llm: "LLM",
  model_router: "Model Router",
  semantic_router: "Semantic Router",
  datasource: "Data source",
  tool: "Tool",
  mcp_server: "MCP server",
};
