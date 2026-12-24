import apiClient from "../utils/apiClient";

// What-if runs over the calls of coding agents (TAS-106, Enterprise). Costs
// arrive in currency units.
const BASE = "/analytics/what-if";
const at = (id) => `${BASE}/${encodeURIComponent(id)}`;

export const whatIfService = {
  // { data, meta, retentionDays }: the caller's runs and the shared ones, newest first.
  list: async (params) => {
    const response = await apiClient.get(BASE, { params });
    return { data: response.data?.data || [], meta: response.data?.meta || {}, retentionDays: response.data?.retention_days };
  },
  get: async (id) => (await apiClient.get(at(id))).data.data,
  // input: name, shared, levers [{ id, params }] and either session_ids or
  // start_date, end_date (YYYY-MM-DD), project_id, agent_type_id.
  create: async (input) => (await apiClient.post(BASE, input)).data.data,
  update: async (id, change) => (await apiClient.patch(at(id), change)).data.data,
  remove: (id) => apiClient.delete(at(id)),
};
