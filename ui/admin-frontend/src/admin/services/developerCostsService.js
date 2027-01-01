import apiClient from "../utils/apiClient";

// What coding agents cost per developer (TAS-116, Enterprise).

/** A page of costs by params.group_by: { data, total, progress, meta, developers, unmatched }. */
export const getDeveloperCosts = async (params) => (await apiClient.get("/analytics/developer-costs", { params })).data;

/** What makes up someone's costs: { data, meta }. */
export const getDeveloperCostEntries = async (params) =>
  (await apiClient.get("/analytics/developer-costs/entries", { params })).data;

/** The prices of vendors' seats, and the vendors that take one: { data, vendors }. */
export const listSeatPrices = async () => (await apiClient.get("/vendor-seat-prices")).data;

export const setSeatPrice = (price) => apiClient.put("/vendor-seat-prices", price);

export const deleteSeatPrice = (id) => apiClient.delete(`/vendor-seat-prices/${id}`);
