import apiClient from "../utils/apiClient";

// Budgets per signed-in user and per agent type (TAS-121, Enterprise).

export const SCOPE_USER = "user";
export const SCOPE_AGENT_TYPE = "agent_type";

// An agent type is free text and may hold a slash; the API takes the rest of
// the path as the key.
const path = (scope, key) => `/identity-budgets/${scope}/${encodeURIComponent(key)}`;

/** The settings of a budget (its alert thresholds), for useBudgetAlerts. */
export const identityBudgetSettingsPath = (scope, key) => `/identity-budget-settings/${scope}/${encodeURIComponent(key)}`;

/**
 * Every budget with its spend, and the Microgateways that do not enforce
 * them: { budgets, olderEdges: { some, edges } }. some is null when it is not
 * known; edges is empty unless the caller may list Microgateways.
 */
export const listIdentityBudgets = async () => {
  const { data } = await apiClient.get("/identity-budgets");
  return {
    budgets: data?.data || [],
    olderEdges: {
      some: data?.some_edges_without_identity_budgets ?? null,
      edges: data?.edges_without_identity_budgets || [],
    },
  };
};

export const setIdentityBudget = async (scope, key, budget) => (await apiClient.put(path(scope, key), budget)).data;

export const removeIdentityBudget = (scope, key) => apiClient.delete(path(scope, key));
