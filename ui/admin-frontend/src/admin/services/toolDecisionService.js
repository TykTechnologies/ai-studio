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
};
