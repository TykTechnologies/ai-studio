import apiClient from '../utils/apiClient';
import { handleApiError } from './utils/errorHandler';

/**
 * Client for the Projects API (/api/v1/projects, Enterprise; DESIGN
 * sections 12 and 14). Every route answers 402 (enterprise_required) in
 * Community Edition; the pages render the upgrade prompt on a 402.
 *
 * Project objects use the JSON:API envelope ({ id, attributes }); the
 * sub-resources (assets, roles, impact, pending push) a plain { data }.
 */

/** The error codes the pages explain specifically (projects.Error codes). */
export const PROJECT_ERRORS = Object.freeze({
  ROLE_LIMIT: 'project_role_limit',
  MANAGED_BY_PROJECT: 'managed_by_project',
});

/** Asset types of a project's asset set (models.ProjectAsset*). */
export const ASSET_TYPES = Object.freeze({
  LLM: 'llm',
  MODEL_ROUTER: 'model_router',
  SEMANTIC_ROUTER: 'semantic_router',
  DATASOURCE: 'datasource',
  TOOL: 'tool',
  MCP_SERVER: 'mcp_server',
  PLUGIN_RESOURCE: 'plugin_resource',
});

/** Project role names (models.ProjectRoleLead / ProjectRoleCoordinator). */
export const PROJECT_ROLES = Object.freeze({ LEAD: 'lead', COORDINATOR: 'coordinator' });

/** The budget code rule (DESIGN section 4), checked again by the server. */
export const BUDGET_CODE_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$/;

// handleApiError keeps the HTTP status and error code on the Error, so the
// pages can tell refusals apart.
const call = async (fn) => {
  try {
    return await fn();
  } catch (error) {
    throw handleApiError(error);
  }
};

const envelope = (attributes) => ({ data: { type: 'projects', attributes } });

/** One page of projects: { data, meta }. params: status, search, workspace_id, page, page_size. */
export const listProjects = (params = {}) =>
  call(async () => {
    const response = await apiClient.get('/projects', { params });
    return { data: response.data?.data || [], meta: response.data?.meta || {} };
  });

export const getProject = (id) => call(async () => (await apiClient.get(`/projects/${id}`)).data.data);

/** Creates a project; attributes as projects.ProjectInput. */
export const createProject = (attributes) =>
  call(async () => (await apiClient.post('/projects', envelope(attributes))).data.data);

/** Changes only the attributes given (PATCH). */
export const updateProject = (id, attributes) =>
  call(async () => (await apiClient.patch(`/projects/${id}`, envelope(attributes))).data.data);

export const deleteProject = (id) => call(async () => apiClient.delete(`/projects/${id}`));

export const archiveProject = (id) => call(async () => (await apiClient.post(`/projects/${id}/archive`)).data?.data);

export const unarchiveProject = (id) => call(async () => (await apiClient.post(`/projects/${id}/unarchive`)).data?.data);

/** The asset set: [{ type, id, name }]. */
export const getProjectAssets = (id) => call(async () => (await apiClient.get(`/projects/${id}/assets`)).data.data || []);

/** Replaces the asset set (every member App follows in one transaction). */
export const setProjectAssets = (id, assets) =>
  call(async () => (await apiClient.put(`/projects/${id}/assets`, { data: toAssetInput(assets) })).data.data || []);

/**
 * What setProjectAssets with this set would change, without changing
 * anything: { member_apps, edge_apps, namespaces, added, removed }. It
 * validates as the PUT does, so a privacy refusal comes back here first.
 */
export const previewProjectAssets = (id, assets) =>
  call(async () => (await apiClient.post(`/projects/${id}/assets/impact`, { data: toAssetInput(assets) })).data.data);

/**
 * Edges serving the project's Apps that have not reported projects_v1
 * (released before it): [{ edge_id, namespace, version, status }].
 */
export const getProjectOlderEdges = (id) =>
  call(async () => (await apiClient.get(`/projects/${id}/older-edges`)).data.data || []);

/** The project's Apps waiting for a push: { workspace_id, apps, namespaces }. */
export const getProjectPendingPush = (id) =>
  call(async () => (await apiClient.get(`/projects/${id}/pending-push`)).data.data);

/** Leads and Coordinators: [{ user_id, role, name, email }]. */
export const getProjectRoles = (id) => call(async () => (await apiClient.get(`/projects/${id}/roles`)).data.data || []);

/** Replaces the Leads and Coordinators. */
export const setProjectRoles = (id, roles) =>
  call(
    async () =>
      (
        await apiClient.put(`/projects/${id}/roles`, {
          data: roles.map((r) => ({ user_id: Number(r.user_id), role: r.role })),
        })
      ).data.data || []
  );

/** Invites a user ({ user_id }) or an email address ({ email }), with an optional allocation. */
export const createProjectInvite = (id, invite) =>
  call(async () => (await apiClient.post(`/projects/${id}/invites`, { data: invite })).data?.data);

/**
 * The caller's own project roles (GET /rbac/me, open to role holders):
 * [{ project_id, role, ... }]. Empty when there are none or the call fails
 * (Community Edition, no access).
 */
export const getMyProjectRoles = async () => {
  try {
    const response = await apiClient.get('/rbac/me');
    return Array.isArray(response.data?.project_roles) ? response.data.project_roles : [];
  } catch {
    return [];
  }
};

/** The project's audit records (resource_type project): { records, total }. */
export const getProjectActivity = (id, { page = 1, pageSize = 25 } = {}) =>
  call(async () => {
    const response = await apiClient.get('/audit/records', {
      params: { resource_type: 'project', resource_id: String(id), page, page_size: pageSize },
    });
    return { records: response.data?.records || [], total: response.data?.total || 0 };
  });

const toAssetInput = (assets) => (assets || []).map((a) => ({ type: a.type, id: String(a.id) }));

const projectsService = {
  listProjects,
  getProject,
  createProject,
  updateProject,
  deleteProject,
  archiveProject,
  unarchiveProject,
  getProjectAssets,
  setProjectAssets,
  previewProjectAssets,
  getProjectPendingPush,
  getProjectRoles,
  setProjectRoles,
  createProjectInvite,
  getMyProjectRoles,
  getProjectActivity,
};

export default projectsService;
