import apiClient from "../utils/apiClient";

// Connectors that import what vendors of coding agents report about their use
// and cost (TAS-112, Enterprise).

const path = (id, action) => `/vendor-connectors/${id}${action ? `/${action}` : ""}`;

/** The connectors, and the vendors that one can be made for: { connectors, vendors }. */
export const listVendorConnectors = async () => {
  const { data } = await apiClient.get("/vendor-connectors");
  return { connectors: data?.data || [], vendors: data?.vendors || [] };
};

export const createVendorConnector = async (input) => (await apiClient.post("/vendor-connectors", input)).data?.data;

export const updateVendorConnector = async (id, input) => (await apiClient.patch(path(id), input)).data?.data;

export const deleteVendorConnector = (id) => apiClient.delete(path(id));

export const setVendorConnectorPaused = (id, paused) => apiClient.post(path(id, paused ? "pause" : "resume"));

/** Whether the vendor answers as expected: { ok, error }. */
export const testVendorConnector = async (id) => (await apiClient.post(path(id, "test"))).data;

export const runVendorConnector = (id) => apiClient.post(path(id, "run"));
