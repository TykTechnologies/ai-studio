import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../../theme';
import OrgOverview from './OrgOverview';
import { getOrgOverview, downloadChargeback, downloadRecords } from '../../../services/projectGovernanceService';
import { EnterpriseFeatureError } from '../../../utils/apiErrors';
import { orgOverview } from './fixtures';

const mockNavigate = jest.fn();
jest.mock('react-router-dom', () => ({ ...jest.requireActual('react-router-dom'), useNavigate: () => mockNavigate }));
jest.mock('../../../services/projectGovernanceService', () => ({
  getOrgOverview: jest.fn(),
  downloadChargeback: jest.fn(async () => {}),
  downloadRecords: jest.fn(async () => {}),
}));

const renderIt = (props = {}) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter>
        <OrgOverview {...props} />
      </MemoryRouter>
    </ThemeProvider>
  );

describe('OrgOverview', () => {
  beforeEach(() => jest.clearAllMocks());

  it('shows the tiles and one row per project, as the API fixture says', async () => {
    getOrgOverview.mockResolvedValue(orgOverview);
    renderIt();
    expect(await screen.findByTestId('tile-in-projects-value')).toHaveTextContent('$150.75');
    expect(screen.getByTestId('tile-in-projects')).toHaveTextContent('of $200.00 in total');
    expect(screen.getByTestId('tile-unattributed-value')).toHaveTextContent('$49.25');
    expect(screen.getByTestId('tile-over-budget-value')).toHaveTextContent('1');
    expect(screen.getByTestId('tile-over-budget')).toHaveTextContent('Blocking requests: 1');
    // No pending-push figure in the response: no tile.
    expect(screen.queryByTestId('tile-pending-pushes')).toBeNull();

    const apollo = screen.getByTestId('overview-row-3');
    expect(within(apollo).getByText('APL-100')).toBeInTheDocument();
    expect(screen.getByTestId('overview-period-spent-3')).toHaveTextContent('$120.50');
    expect(screen.getByTestId('overview-period-spent-3')).toHaveTextContent('24.1%');
    expect(screen.getByTestId('overview-forecast-3')).toHaveTextContent('~$415.25');
    expect(apollo).toHaveTextContent('$500.00'); // ceiling
    expect(apollo).toHaveTextContent('$400.00'); // allocated
    expect(apollo).toHaveTextContent('3 / 4');
    expect(apollo).toHaveTextContent('$130.75');
    expect(apollo).toHaveTextContent('12,345');
    expect(apollo).toHaveTextContent('42');
    expect(screen.getByTestId('sparkline-3').tagName.toLowerCase()).toBe('svg');

    const gemini = screen.getByTestId('overview-row-4');
    expect(screen.getByTestId('overview-forecast-4')).toHaveTextContent('—');
    expect(within(gemini).getByText('Blocking')).toBeInTheDocument();
    expect(screen.getByTestId('sparkline-4')).toHaveTextContent('—');

    fireEvent.click(apollo);
    expect(mockNavigate).toHaveBeenCalledWith('/admin/projects/3', { state: { tab: 'Overview' } });
  });

  it('hides unattributed spend from callers who do not read every project (null)', async () => {
    getOrgOverview.mockResolvedValue({ ...orgOverview, unattributed: null, total: null });
    renderIt();
    expect(await screen.findByTestId('tile-in-projects')).toHaveTextContent('Projects you can read');
    expect(screen.queryByTestId('tile-unattributed')).toBeNull();
  });

  it('shows the pending pushes tile when the API reports the figure', async () => {
    getOrgOverview.mockResolvedValue({ ...orgOverview, pending_pushes: 2 });
    renderIt();
    expect(await screen.findByTestId('tile-pending-pushes-value')).toHaveTextContent('2');
    // pending_pushes counts projects, not Apps.
    expect(screen.getByTestId('tile-pending-pushes')).toHaveTextContent('Projects with changes waiting for an edge push');
  });

  it('splits a mixed-currency range and warns', async () => {
    getOrgOverview.mockResolvedValue({
      ...orgOverview,
      in_projects: { USD: 10, EUR: 5 },
      total: { USD: 20, EUR: 5 },
      unattributed: { USD: 10 },
      projects: [
        {
          ...orgOverview.projects[0],
          spent: { USD: 10, EUR: 5 },
          daily: [
            { date: '2026-12-08', spent: { USD: 10 }, requests: 1, total_tokens: 1 },
            { date: '2026-12-09', spent: { EUR: 5 }, requests: 1, total_tokens: 1 },
            { date: '2026-12-10', spent: {}, requests: 0, total_tokens: 0 },
          ],
          period: { ...orgOverview.projects[0].period, mixed_currency: true, spent_by_currency: { USD: 10, EUR: 5 }, forecast: null },
        },
      ],
    });
    renderIt();
    expect(await screen.findByTestId('mixed-currency')).toBeInTheDocument();
    expect(screen.getByTestId('tile-in-projects-value')).toHaveTextContent('EUR 5.00, USD 10.00');
    expect(screen.getByTestId('overview-period-spent-3')).toHaveTextContent('EUR 5.00, USD 10.00');
    expect(within(screen.getByTestId('overview-row-3')).getByText('Mixed currency')).toBeInTheDocument();
    expect(screen.getByTestId('sparkline-3')).toHaveTextContent('—');
  });

  it('says so when there are no projects', async () => {
    getOrgOverview.mockResolvedValue({ ...orgOverview, in_projects: {}, projects: [], over_budget: 0, blocking: 0 });
    renderIt();
    expect(await screen.findByTestId('org-overview-empty')).toBeInTheDocument();
    expect(screen.getByTestId('tile-in-projects-value')).toHaveTextContent('$0.00');
  });

  it('renders nothing in Community Edition (402)', async () => {
    getOrgOverview.mockRejectedValue(new EnterpriseFeatureError('Enterprise feature'));
    const { container } = renderIt();
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it('refetches for a new range and exports the range', async () => {
    getOrgOverview.mockResolvedValue(orgOverview);
    renderIt();
    await screen.findByTestId('org-overview-table');
    fireEvent.change(screen.getByTestId('range-start'), { target: { value: '2026-12-01' } });
    await waitFor(() =>
      expect(getOrgOverview).toHaveBeenLastCalledWith(expect.objectContaining({ start_date: '2026-12-01' }))
    );
    fireEvent.click(screen.getByTestId('export-records'));
    await waitFor(() =>
      expect(downloadRecords).toHaveBeenCalledWith(expect.objectContaining({ start_date: '2026-12-01' }))
    );
    fireEvent.click(screen.getByLabelText('One row per member'));
    fireEvent.click(screen.getByTestId('export-chargeback'));
    await waitFor(() =>
      expect(downloadChargeback).toHaveBeenCalledWith(
        expect.objectContaining({ start_date: '2026-12-01', period: 'month', by: 'member' })
      )
    );
    expect(downloadChargeback.mock.calls[0][0].project_id).toBeUndefined();
  });
});
