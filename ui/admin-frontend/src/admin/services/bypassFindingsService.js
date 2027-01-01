import apiClient from "../utils/apiClient";

// Users and keys that seem to use a coding agent around the gateway or its policy
// (TAS-112, Enterprise): reading needs vendor-usage:read, changing vendor-usage:write.
export const bypassFindingsService = {
  list: async (params) => {
    const { data } = await apiClient.get("/bypass-findings", { params });
    return { rows: data?.data || [], total: data?.meta?.total_count || 0 };
  },
  // Agents' calls with an App key or an external token, which are no findings.
  unverifiableCalls: async () => {
    const { data } = await apiClient.get("/bypass-findings/unverifiable-calls");
    return { rows: data?.data || [], ...data?.meta };
  },
  setStatus: (id, status) => apiClient.put(`/bypass-findings/${id}/status`, { status }),
};
