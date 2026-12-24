import apiClient from "../utils/apiClient";

// The agent type catalog (TAS-83): agent-types:read, write and delete.
export const agentTypeService = {
  // { data, meta: { discovered, discovered_limit, discovered_full } }
  list: async () => {
    const response = await apiClient.get("/agent-types");
    return { data: response.data?.data || [], meta: response.data?.meta || {} };
  },
  create: (input) => apiClient.post("/agent-types", input),
  // A field left out keeps its value.
  update: (id, input) => apiClient.put(`/agent-types/${encodeURIComponent(id)}`, input),
  remove: (id) => apiClient.delete(`/agent-types/${encodeURIComponent(id)}`),
};
