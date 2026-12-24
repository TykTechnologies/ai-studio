import apiClient from "../utils/apiClient";

const data = (response) => response.data?.data;

// The context ledger's taxonomies (TAS-104, Enterprise), for full
// administrators. updatedAt is the draft's updated_at when it was read: the API
// refuses a change of a draft that someone else has changed since.
export const taxonomyService = {
  list: async () => data(await apiClient.get("/taxonomies")) || [],
  fork: async (input) => data(await apiClient.post("/taxonomies", input)),
  rename: async (id, input) => data(await apiClient.put(`/taxonomies/${id}`, input)),
  version: async (id, version) => data(await apiClient.get(`/taxonomies/${id}/versions/${version}`)),
  startDraft: async (id) => data(await apiClient.post(`/taxonomies/${id}/draft`)),
  saveDraft: async (id, updatedAt, categories) =>
    data(await apiClient.put(`/taxonomies/${id}/draft`, { updated_at: updatedAt, categories })),
  discardDraft: (id, updatedAt) => apiClient.delete(`/taxonomies/${id}/draft`, { params: { updated_at: updatedAt } }),
  publish: async (id, updatedAt) => data(await apiClient.post(`/taxonomies/${id}/publish`, { updated_at: updatedAt })),
};
