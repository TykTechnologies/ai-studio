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
  // request_id is only there with proxy-logs:read. While agent tracing is on,
  // and with traces:read, each has trace_session_id and trace_span_id, or
  // trace_missing_reason.
  calls: (id, params) => page(`/analytics/coding-sessions/${encodeURIComponent(id)}/calls`, params),

  // The agent traces with calls of the session, or of those it started, latest
  // first (Enterprise, needs traces:read): { data, total_count, missing_reason }.
  traces: async (id) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/traces`);
    return response.data;
  },

  // From the context ledger (TAS-105, Enterprise): what the context of the
  // session's own calls was made of, without those of the sessions it started.
  breakdown: async (id) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/breakdown`);
    return response.data.data;
  },

  // Its turns, oldest first, each with its usage by category:
  // { data, meta, calls, covered_calls, kept_from }.
  turns: async (id, params) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/turns`, { params });
    return response.data;
  },

  // Of any call that calls() lists: { covered, usage, raw_expired_on }.
  // 503 when busy.
  callBreakdown: async (id, callId) => {
    const response = await apiClient.get(
      `/analytics/coding-sessions/${encodeURIComponent(id)}/calls/${encodeURIComponent(callId)}/breakdown`,
    );
    return response.data.data;
  },

  // What filters and guardrails flagged in it, last ones first:
  // { data, meta, truncated, raw_expired_on }. Needs compliance:read. 503 when
  // busy.
  screeningHits: async (id, params) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/screening-hits`, { params });
    return response.data;
  },

  // What fixed rules found in it, those that waste most first:
  // { data, calls, covered_calls, updated_at }.
  insights: async (id) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/insights`);
    return response.data;
  },

  // The same of all sessions, latest first: { data, meta, totals, calls,
  // covered_calls }. params: those of ledgerTotals but group_by; rule, page,
  // page_size.
  allInsights: async (params) => {
    const response = await apiClient.get("/analytics/insights", { params });
    return response.data;
  },

  // Tool results, those that cost most first:
  // { data, meta, calls, covered_calls, raw_expired_on }. 503 when busy.
  toolCalls: async (id, params) => {
    const response = await apiClient.get(`/analytics/coding-sessions/${encodeURIComponent(id)}/tool-calls`, { params });
    return response.data;
  },

  // What the context of all sessions was made of (Enterprise), by group_by
  // agent_type, category or tool: { data, calls, covered_calls }. Further
  // params: start_date, end_date, agent_type_id, app_id, project_id, team_id,
  // user_id (0: none).
  ledgerTotals: async (params) => {
    const response = await apiClient.get("/analytics/ledger", { params });
    return response.data;
  },

  // Usage by repository and currency, most expensive first: { rows, truncated }.
  // A row with other is the sum of repositories that are not kept apart.
  usageByRepository: async (params) => {
    const response = await apiClient.get("/analytics/repository-usage", { params });
    return { rows: response.data?.rows || [], truncated: Boolean(response.data?.truncated) };
  },

  // Usage by agent type as the catalog lists it: { rows, truncated }.
  usageByAgentType: async (params) => {
    const response = await apiClient.get("/analytics/identity-usage", {
      params: { ...params, group_by: "catalog_agent_type" },
    });
    return { rows: response.data?.rows || [], truncated: Boolean(response.data?.truncated) };
  },
};
