import apiClient from '../utils/apiClient';
import { downloadRecords } from './projectGovernanceService';

jest.mock('../utils/apiClient', () => ({ __esModule: true, default: { get: jest.fn() } }));

describe('projectGovernanceService downloads', () => {
  it("reports a refused export with the API's message, not the status line", async () => {
    const body = JSON.stringify({ errors: [{ title: 'Bad Request', detail: 'the range is at most 366 days' }] });
    const err = new Error('Request failed with status code 400');
    err.response = { status: 400, data: { text: async () => body } };
    apiClient.get.mockRejectedValue(err);
    await expect(downloadRecords({ start_date: '2024-01-01', end_date: '2026-12-09' })).rejects.toMatchObject({
      message: 'the range is at most 366 days',
      status: 400,
    });
    expect(apiClient.get).toHaveBeenCalledWith('/analytics/projects/export/records', expect.objectContaining({ responseType: 'blob' }));
  });
});
