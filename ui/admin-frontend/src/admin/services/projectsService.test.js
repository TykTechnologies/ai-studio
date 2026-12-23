import { getProjectOlderEdges } from './projectsService';
import apiClient from '../utils/apiClient';

jest.mock('../utils/apiClient');

describe('getProjectOlderEdges', () => {
  afterEach(() => jest.clearAllMocks());

  it('returns the edge lists of the project', async () => {
    const older = [{ edge_id: 'edge-old', namespace: '', version: '', status: 'registered' }];
    const withoutPersonalKeys = [{ edge_id: 'edge-od', namespace: 'eu', version: '2.4.0', status: 'connected' }];
    apiClient.get.mockResolvedValue({ data: { data: older, without_personal_keys: withoutPersonalKeys, without_agent_types: older } });
    await expect(getProjectOlderEdges('7')).resolves.toEqual({ older, withoutPersonalKeys, withoutAgentTypes: older });
    expect(apiClient.get).toHaveBeenCalledWith('/projects/7/older-edges');
  });

  it('treats missing lists as empty', async () => {
    apiClient.get.mockResolvedValue({ data: { data: null } });
    await expect(getProjectOlderEdges('7')).resolves.toEqual({ older: [], withoutPersonalKeys: [], withoutAgentTypes: [] });
  });
});
