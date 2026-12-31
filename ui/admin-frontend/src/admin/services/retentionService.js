import apiClient from "../utils/apiClient";

export const retentionService = {
  // For each data set, the UTC midnight before which its records were removed;
  // null when none were: { llm_chat_records, proxy_logs, compliance_events }.
  removed: async () => {
    const response = await apiClient.get("/retention-removed");
    return response.data.data;
  },
};
