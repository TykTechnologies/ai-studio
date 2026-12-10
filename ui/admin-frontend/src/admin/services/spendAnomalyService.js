import apiClient from "../utils/apiClient";
import pubClient from "../utils/pubClient";

// Spend anomalies (TAS-64). The admin API under /api/v1 (list, detail,
// actions, settings and mutes) and the owners' view under /common (list,
// detail, acknowledge). Amounts arrive in currency units for cost. Every
// route is 404 while SPEND_ANOMALIES_ENABLED is off.

const attributesBody = (attributes) => ({ data: { attributes } });

// list params: scope_type, scope_id, type, severity, status, from, to
// (RFC 3339, window overlap), sort (prefix - for descending), page,
// page_size, all. Returns { data, meta }.
const list = (client, path) => async (params = {}) => {
  const response = await client.get(path, { params });
  return { data: response.data.data || [], meta: response.data.meta || {} };
};

// The anomaly with its series (window ±48 h) and, for admins, links.
const get = (client, path) => async (id) => {
  const response = await client.get(`${path}/${id}`);
  return response.data.data;
};

export const spendAnomalyService = {
  list: list(apiClient, "/spend-anomalies"),
  get: get(apiClient, "/spend-anomalies"),

  // action: acknowledge, resolve or expected. 409 when the status does
  // not allow it.
  act: async (id, action, reason = "") => {
    const response = await apiClient.patch(`/spend-anomalies/${id}`, attributesBody({ action, reason }));
    return response.data.data;
  },

  getSettings: async () => {
    const response = await apiClient.get("/spend-anomaly-settings");
    return response.data.data;
  },

  // Replaces the settings; enabled is required.
  putSettings: async (attributes) => {
    const response = await apiClient.put("/spend-anomaly-settings", attributesBody(attributes));
    return response.data.data;
  },

  listMutes: list(apiClient, "/spend-anomaly-mutes"),

  createMute: async (attributes) => {
    const response = await apiClient.post("/spend-anomaly-mutes", attributesBody(attributes));
    return response.data.data;
  },

  // starts_at, ends_at, reason and external_id; omitted fields are kept.
  updateMute: async (id, attributes) => {
    const response = await apiClient.patch(`/spend-anomaly-mutes/${id}`, attributesBody(attributes));
    return response.data.data;
  },

  cancelMute: async (id) => {
    const response = await apiClient.delete(`/spend-anomaly-mutes/${id}`);
    return response.data?.data;
  },
};

// The owners' view: anomalies of the Apps and Teams the user owns. Anyone
// else's anomaly is 404.
export const mySpendAnomalyService = {
  list: list(pubClient, "/common/spend-anomalies"),
  get: get(pubClient, "/common/spend-anomalies"),

  acknowledge: async (id, reason = "") => {
    const response = await pubClient.post(`/common/spend-anomalies/${id}/acknowledge`, attributesBody({ reason }));
    return response.data.data;
  },
};
