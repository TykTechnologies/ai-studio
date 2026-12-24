import apiClient from "../utils/apiClient";

// The sign-ins of coding agents with the state of their policy (TAS-102,
// Enterprise): needs policy-packs:read and users:read.
export const policyClientService = {
  // params: state, pack_id, page, page_size.
  list: async (params) => {
    const { data, headers } = await apiClient.get("/policy-clients", { params });
    return { clients: data?.data || [], totalPages: Number(headers?.["x-total-pages"]) || 1 };
  },
};
