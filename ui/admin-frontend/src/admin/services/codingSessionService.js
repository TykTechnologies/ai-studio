import apiClient from "../utils/apiClient";

// Sessions of coding agents (TAS-83), in both editions. Costs arrive in
// currency units. Lists return { data, meta }.
const page = async (path, params) => {
  const response = await apiClient.get(path, { params });
  return { data: response.data?.data || [], meta: response.data?.meta || {} };
};

export const codingSessionService = {
  // params: start_date, end_date (YYYY-MM-DD), agent_type_id, app_id, user_id
  // (0: no known user), session_id, page, page_size.
  list: (params) => page("/analytics/coding-sessions", params),

  // session_id is only there with proxy-logs:read, here and in the list.
  get: async (id) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}`);
    return response.data.data;
  },

  // The calls of the session and of those it started, oldest first.
  // request_id is only there with proxy-logs:read.
  calls: (id, params) => page(`/analytics/coding-sessions/${encodeURIComponent(id)}/calls`, params),

  // Usage by agent type as the catalog lists it: { rows, truncated }.
  usageByAgentType: async (params) => {
    const response = await apiClient.get("/analytics/identity-usage", {
      params: { ...params, group_by: "catalog_agent_type" },
    });
    return { rows: response.data?.rows || [], truncated: Boolean(response.data?.truncated) };
  },
};
