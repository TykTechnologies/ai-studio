import apiClient from "../utils/apiClient";

// What tool rules decided about the calls of coding agents (TAS-109,
// Enterprise): needs tool-decisions:read.
export const toolDecisionService = {
  // params: from, user_id, agent_type, session_id, pack_id, rule_id, outcome,
  // gap, cursor. One page, the newest first.
  list: async (params) => {
    const { data } = await apiClient.get("/tool-decisions", { params });
    return { decisions: data?.data || [], next: data?.next_cursor || null };
  },
  // { retention_days, default_retention_days, max_retention_days,
  // oldest_decision_at }. Only full administrators save.
  settings: async () => (await apiClient.get("/tool-decision-settings")).data.data,
  saveSettings: async (settings) => (await apiClient.put("/tool-decision-settings", settings)).data.data,
};
