import apiClient from '../utils/apiClient';
import { handleApiError } from './utils/errorHandler';

/**
 * Client for the Projects governance reads and exports (DESIGN section 13,
 * Enterprise; 402 in Community Edition). Every read takes a range
 * ({ start_date, end_date }, YYYY-MM-DD, end inclusive, at most 366 days)
 * and answers { data }. Amounts are maps by currency, never added across
 * currencies.
 */

const call = async (fn) => {
  try {
    return await fn();
  } catch (error) {
    throw handleApiError(error);
  }
};

const read = (path, params) => call(async () => (await apiClient.get(path, { params })).data.data);

/** The organisation overview. params: start_date, end_date, workspace_id. */
export const getOrgOverview = (params = {}) => read('/analytics/projects/overview', params);

/** One project's Overview tab. */
export const getProjectOverview = (id, params = {}) => read(`/analytics/projects/${id}/overview`, params);

/** One member's figures in a project. */
export const getProjectMemberUsage = (id, userId, params = {}) =>
  read(`/analytics/projects/${id}/members/${userId}`, params);

/** One user's spend in each of their projects and outside projects. */
export const getUserProjects = (userId, params = {}) => read(`/analytics/users/${userId}/projects`, params);

// A refused export answers JSON in a Blob (responseType blob); read it so
// the error carries the API's message rather than the HTTP status line.
export const readBlobError = async (error) => {
  const data = error?.response?.data;
  if (data && typeof data.text === 'function') {
    try {
      error.response.data = JSON.parse(await data.text());
    } catch {
      // not JSON: keep the generic message
    }
  }
  return error;
};

const download = (path, params, filename) =>
  call(async () => {
    let response;
    try {
      response = await apiClient.get(path, { params, responseType: 'blob' });
    } catch (error) {
      throw await readBlobError(error);
    }
    const url = window.URL.createObjectURL(new Blob([response.data], { type: 'text/csv' }));
    const link = document.createElement('a');
    link.href = url;
    link.setAttribute('download', filename);
    document.body.appendChild(link);
    link.click();
    link.remove();
    window.URL.revokeObjectURL(url);
  });

const suffix = (params) => `${params.start_date || ''}_${params.end_date || ''}`.replace(/^_|_$/g, '') || 'range';

/**
 * The chargeback CSV (period x budget code, optionally x member). params:
 * start_date, end_date, period (month, week, day), by ('member'), project_id.
 */
export const downloadChargeback = (params = {}) =>
  download('/analytics/projects/export/chargeback', params, `chargeback_${suffix(params)}.csv`);

/** The record-level CSV. params: start_date, end_date, project_id. */
export const downloadRecords = (params = {}) =>
  download('/analytics/projects/export/records', params, `project_records_${suffix(params)}.csv`);

const projectGovernanceService = {
  getOrgOverview,
  getProjectOverview,
  getProjectMemberUsage,
  getUserProjects,
  downloadChargeback,
  downloadRecords,
};

export default projectGovernanceService;
