// Bodies of the My agents routes (api/portal_agent_handlers.go).
export const usage = (over = {}) => ({
  app_id: "1",
  current_spend: 3,
  monthly_budget: 20,
  percentage: 15,
  currency: "USD",
  last_access_at: "2026-12-20T10:00:00Z",
  requests_30d: 4,
  ...over,
});

// access of an agent's detail (services.AgentAccess).
export const access = (over = {}) => ({ models: [], tools: [], datasources: [], mcp_servers: [], ...over });

export const agent = (id, over = {}) => ({
  id,
  name: `Agent ${id}`,
  description: "",
  agent_type: "claude_code",
  agent_status: "active",
  min_assurance: "jwt",
  app_active: true,
  key_active: true,
  owner_type: "user",
  mine: true,
  project_id: null,
  can_manage: true,
  created_at: "2026-12-01T00:00:00Z",
  last_seen_at: "2026-12-20T10:00:00Z",
  usage: usage({ app_id: String(id) }),
  ...over,
});

export const page = (data, over = {}) => ({
  data,
  meta: { total: data.length, page: 1, page_size: 25 },
  spend_tracked: true,
  ...over,
});
