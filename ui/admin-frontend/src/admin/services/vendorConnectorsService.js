import apiClient from "../utils/apiClient";

// Connectors that import what vendors of coding agents report about their use
// and cost (TAS-112, Enterprise).

const path = (id, action) => `/vendor-connectors/${id}${action ? `/${action}` : ""}`;

/** The connectors, and the vendors that one can be made for: { connectors, vendors, duplicates }. */
export const listVendorConnectors = async () => {
  const { data } = await apiClient.get("/vendor-connectors");
  return { connectors: data?.data || [], vendors: data?.vendors || [], duplicates: data?.duplicates || [] };
};

export const createVendorConnector = async (input) => (await apiClient.post("/vendor-connectors", input)).data?.data;

export const updateVendorConnector = async (id, input) => (await apiClient.patch(path(id), input)).data?.data;

export const deleteVendorConnector = (id) => apiClient.delete(path(id));

export const setVendorConnectorPaused = (id, paused) => apiClient.post(path(id, paused ? "pause" : "resume"));

/** Whether the vendor answers as expected: { ok, error }. */
export const testVendorConnector = async (id) => (await apiClient.post(path(id, "test"))).data;

export const runVendorConnector = (id) => apiClient.post(path(id, "run"));

// Which Studio user a vendor's user is, for vendors that report user names.
const identityPath = (vendor, id) => `/vendor-identities/${encodeURIComponent(vendor)}${id ? `/${encodeURIComponent(id)}` : ""}`;

/** A page of a vendor's users: { data, total, unmapped }. */
export const listVendorIdentities = async (vendor, params) => (await apiClient.get(identityPath(vendor), { params })).data;

export const setVendorIdentity = (vendor, id, email) => apiClient.put(identityPath(vendor, id), { email });

export const deleteVendorIdentity = (vendor, id) => apiClient.delete(identityPath(vendor, id));

/** Maps many users: { mapped, unchanged, refused: [{ line, reason }] }. */
export const importVendorIdentities = async (vendor, csv) => (await apiClient.post(identityPath(vendor, "import"), { csv })).data;
