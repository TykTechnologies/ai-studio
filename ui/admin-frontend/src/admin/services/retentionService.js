import apiClient from "../utils/apiClient";

// dataset is "llm_chat_records", "proxy_logs" or "compliance_events".
export const retentionService = {
  // For each data set, the UTC midnight before which its records were removed;
  // null when none were: { llm_chat_records, proxy_logs, compliance_events }.
  removed: async () => {
    const response = await apiClient.get("/retention-removed");
    return response.data.data;
  },

  // The rest is for full administrators.

  // { datasets, purge }: the periods, and what the purge does now.
  settings: async () => {
    const response = await apiClient.get("/retention-settings");
    return response.data.data;
  },
  // What a period would delete now.
  preview: async (dataset, days) => {
    const response = await apiClient.get("/retention-settings/preview", { params: { dataset, days } });
    return response.data.data;
  },
  // days is null to keep everything, and updatedAt the updated_at of the setting
  // that is changed, as it was read. Answers 409 when it was changed since.
  save: async (dataset, { days, updatedAt, confirm }) => {
    const response = await apiClient.put(`/retention-settings/${dataset}`, {
      retention_days: days,
      updated_at: updatedAt,
      confirm,
    });
    return response.data.data;
  },
  runs: async (limit) => {
    const response = await apiClient.get("/retention-runs", { params: { limit } });
    return response.data.data;
  },
};
