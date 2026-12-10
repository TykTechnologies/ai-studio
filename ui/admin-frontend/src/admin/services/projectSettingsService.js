import apiClient from '../utils/apiClient';
import { handleApiError } from './utils/errorHandler';

/**
 * Client for Settings > Projects (/api/v1/project-settings, Enterprise;
 * DESIGN sections 9 and 12). The settings are global configuration: they
 * need projects read (write to change them) granted globally, not in a
 * Workspace. Community Edition answers 402.
 */

const call = async (fn) => {
  try {
    return await fn();
  } catch (error) {
    throw handleApiError(error);
  }
};

/** { personal_keys_enabled, require_project, updated_at } (a plain object, no envelope). */
export const getProjectSettings = () => call(async () => (await apiClient.get('/project-settings')).data);

/** Replaces both settings; answers the stored settings. */
export const updateProjectSettings = ({ personal_keys_enabled: personalKeys, require_project: requireProject }) =>
  call(
    async () =>
      (
        await apiClient.put('/project-settings', {
          personal_keys_enabled: Boolean(personalKeys),
          require_project: Boolean(requireProject),
        })
      ).data
  );

/**
 * Edges serving any project's Apps that refuse personal project keys:
 * { older, withoutPersonalKeys }, each [{ edge_id, namespace, version,
 * status }]. older were released before projects_v1; withoutPersonalKeys
 * report projects_v1 but run without full credential sync.
 */
export const getOlderProjectEdges = () =>
  call(async () => {
    const body = (await apiClient.get('/project-settings/older-edges')).data || {};
    return { older: body.data || [], withoutPersonalKeys: body.without_personal_keys || [] };
  });

const projectSettingsService = { getProjectSettings, updateProjectSettings, getOlderProjectEdges };

export default projectSettingsService;
