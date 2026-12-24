import pubClient from "../../admin/utils/pubClient";

// How coding agents are set up with one of the caller's Apps
// (services.AgentSetup; Community Edition). providerId is the model provider
// the user picked, if any.
export const getAppAgentSetup = async (appId, providerId) => {
  const response = await pubClient.get(`/common/apps/${appId}/agent-setup`, {
    params: providerId ? { provider_id: providerId } : {},
  });
  return response.data?.data || [];
};
