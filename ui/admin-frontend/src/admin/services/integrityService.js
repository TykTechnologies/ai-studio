import apiClient from "../utils/apiClient";

const page = async (path, params) => {
  const { data } = await apiClient.get(path, { params });
  return { rows: data?.data || [], total: data?.meta?.total_count || 0 };
};
const one = async (request) => (await request).data?.data;

// The versions of each kind have a list of their own.
export const VERSION_PATHS = { tool_definition: "/tool-definitions", instruction_file: "/instruction-files" };

// Integrity of the tools and instruction files of coding agents (TAS-111,
// Enterprise): reading needs agent-integrity:read, changing agent-integrity:write,
// and the setting a full administrator.
export const integrityService = {
  alerts: (params) => page("/integrity-alerts", params),
  alert: (id) => one(apiClient.get(`/integrity-alerts/${id}`)),
  sessions: (id, params) => page(`/integrity-alerts/${id}/sessions`, params),
  // { current, previous }, each { state, text }. Reading it is audited.
  content: (id) => one(apiClient.get(`/integrity-alerts/${id}/content`)),
  // Approving says which flags the user saw. With another one that hides text the
  // answer is 409, with alert_id and the new flags.
  approveAlert: ({ id, flags }) => one(apiClient.post(`/integrity-alerts/${id}/approve`, { flags: flags || [] })),
  versions: (kind, params) => page(VERSION_PATHS[kind], params),
  approveVersion: (kind, { id, flags }) => one(apiClient.post(`${VERSION_PATHS[kind]}/${id}/approve`, { flags: flags || [] })),
  watch: (versionId, watched) => one(apiClient.put(`/tool-definitions/${versionId}/watch`, { watched })),
  limits: () => one(apiClient.get("/integrity-limits")),
  closeLimit: ({ kind, namespace, app_id }) => apiClient.post("/integrity-limits/close", { kind, namespace, app_id }),
  settings: () => one(apiClient.get("/integrity-settings")),
  saveSettings: (settings) => one(apiClient.put("/integrity-settings", settings)),
};
