// Portal Projects API fixtures, shaped as the API answers (MyProjectView,
// ProjectInboxInvite, MyProjectUsage).
export const myProject = (id, name, code, extra = {}) => ({
  project: {
    type: "projects",
    id: String(id),
    attributes: { name, budget_code: code, status: "active", description: "", monthly_budget: 100 },
  },
  status: "active",
  app_id: 100 + id,
  assets: [
    { type: "llm", id: "1", name: "OpenAI Prod" },
    { type: "llm", id: "2", name: "Claude" },
    { type: "tool", id: "9", name: "Weather" },
  ],
  joined_at: "2026-12-01T00:00:00Z",
  ...extra,
});

export const invite = (id, projectId, extra = {}) => ({
  id,
  project_id: projectId,
  status: "pending",
  allocation: 25,
  expires_at: "2026-12-20T00:00:00Z",
  project_name: "Apollo",
  budget_code: "APL-1",
  invited_by_name: "Ada Admin",
  assets: [{ type: "llm", id: "1", name: "OpenAI Prod" }],
  ...extra,
});

export const usage = (projectId, extra = {}) => ({
  project_id: projectId,
  spend_tracked: true,
  usage: {
    app_id: String(100 + projectId),
    current_spend: 5,
    monthly_budget: 20,
    budget_period: "",
    percentage: 25,
    budget_start_date: "2026-12-01T00:00:00Z",
    last_access_at: "2026-12-08T10:00:00Z",
    requests_30d: 12,
    currency: "USD",
  },
  ceiling_percentage: 40,
  ...extra,
});
