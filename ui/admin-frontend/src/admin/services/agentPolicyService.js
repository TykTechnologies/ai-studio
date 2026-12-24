import apiClient from "../utils/apiClient";

const base = (id) => `/policy-packs/${encodeURIComponent(id)}`;
const data = (response) => response.data?.data;

// The policies of coding agents (TAS-100): policy-packs:read, write, delete
// and publish. A request that puts a policy in force takes the agent types
// the admin confirmed; see usePolicyConfirmation.
export const agentPolicyService = {
  list: async () => data(await apiClient.get("/policy-packs")) || [],
  get: async (id) => data(await apiClient.get(base(id))),
  create: async (input) => data(await apiClient.post("/policy-packs", input)),
  update: async (id, input) => data(await apiClient.put(base(id), input)),
  remove: (id) => apiClient.delete(base(id)),
  // Newest first, without the policy documents.
  versions: async (id) => data(await apiClient.get(`${base(id)}/versions`)) || [],
  version: async (id, version) => data(await apiClient.get(`${base(id)}/versions/${encodeURIComponent(version)}`)),
  rollback: async (id, version, confirmed) =>
    data(await apiClient.post(`${base(id)}/rollback`, { version, confirmed_agent_types: confirmed })),
  // Of every policy.
  assignments: async () => data(await apiClient.get("/policy-assignments")) || [],
};
