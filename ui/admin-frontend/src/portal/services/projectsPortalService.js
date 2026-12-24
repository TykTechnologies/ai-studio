import pubClient from "../../admin/utils/pubClient";

// The portal's Projects routes (api/api.go, /common): each acts only on the
// caller's own invites, memberships and personal key. Responses are
// unwrapped to their `data`.

// PROJECT_INVITES_CHANGED is dispatched on window after anything that
// changes the caller's pending invites (join, decline), so the nav badge
// reloads.
export const PROJECT_INVITES_CHANGED = "project-invites-changed";

export const notifyInvitesChanged = () => {
  window.dispatchEvent(new Event(PROJECT_INVITES_CHANGED));
};

const data = (response) => response.data?.data;

export const listMyInvites = async () => data(await pubClient.get("/common/project-invites")) || [];

export const acceptInvite = async (inviteId) =>
  data(await pubClient.post(`/common/project-invites/${inviteId}/accept`));

export const declineInvite = (inviteId) => pubClient.post(`/common/project-invites/${inviteId}/decline`);

export const listMyProjects = async () => data(await pubClient.get("/common/projects")) || [];

export const getMyProject = async (projectId) => data(await pubClient.get(`/common/projects/${projectId}`));

export const getMyProjectUsage = async (projectId) =>
  data(await pubClient.get(`/common/projects/${projectId}/usage`));

// How coding agents are set up for the project (services.AgentSetup).
// providerId is the model provider the user picked, if any.
export const getAgentSetup = async (projectId, providerId) =>
  data(
    await pubClient.get(`/common/projects/${projectId}/agent-setup`, {
      params: providerId ? { provider_id: providerId } : {},
    })
  ) || [];

export const leaveProject = (projectId) => pubClient.post(`/common/projects/${projectId}/leave`);

export const getProjectKey = async (projectId) => data(await pubClient.get(`/common/projects/${projectId}/key`));

export const rotateProjectKey = async (projectId) =>
  data(await pubClient.post(`/common/projects/${projectId}/key/rotate`));

export const getPersonalKey = async () => data(await pubClient.get("/common/personal-key"));

export const createPersonalKey = async (defaultProjectId) =>
  data(await pubClient.post("/common/personal-key", { data: { default_project_id: defaultProjectId } }));

export const rotatePersonalKey = async () => data(await pubClient.post("/common/personal-key/rotate"));

export const revokePersonalKey = () => pubClient.delete("/common/personal-key");

export const setDefaultProject = async (projectId) =>
  data(await pubClient.put("/common/personal-key/default-project", { data: { default_project_id: projectId } }));

// The member's spend trend, from the usage chart of their own key in the
// project (GET /common/apps/:id/analytics/usage; the API checks ownership).
export const getUsageTrend = async (appId, startDate, endDate) =>
  (
    await pubClient.get(`/common/apps/${appId}/analytics/usage`, {
      params: { start_date: startDate, end_date: endDate },
    })
  ).data;

// withoutSecret keeps what the page shows of a key at rest: never the
// secret, which is fetched again only when the user asks to see or copy it.
export const withoutSecret = (key) => {
  if (!key) return key;
  const { secret, ...rest } = key;
  return rest;
};

// errorText is the API's error detail, or fallback.
export const errorText = (error, fallback) =>
  error?.response?.data?.errors?.[0]?.detail || fallback;
