import React from 'react';
import { render, screen, fireEvent, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../../theme';
import ProjectOverviewTab from './ProjectOverviewTab';
import {
  getProjectOverview,
  getProjectMemberUsage,
  downloadRecords,
} from '../../../services/projectGovernanceService';
import { projectOverview, memberUsage } from './fixtures';

jest.mock('react-chartjs-2', () => ({
  Bar: ({ data }) => (
    <div data-testid="bar-chart">{data.datasets.map((d) => `${d.label}:${d.data.join(',')}`).join(';')}</div>
  ),
}));
const mockCan = jest.fn(() => true);
jest.mock('../../../context/PermissionsContext', () => ({
  usePermissions: () => ({ can: mockCan, canAnywhere: mockCan }),
}));
jest.mock('../../../services/projectGovernanceService', () => ({
  getProjectOverview: jest.fn(),
  getProjectMemberUsage: jest.fn(),
  downloadChargeback: jest.fn(async () => {}),
  downloadRecords: jest.fn(async () => {}),
}));

const renderIt = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter>
        <ProjectOverviewTab projectId="3" />
      </MemoryRouter>
    </ThemeProvider>
  );

describe('ProjectOverviewTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockCan.mockImplementation(() => true);
  });

  it('shows the period tiles as the API fixture says', async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    renderIt();
    expect(await screen.findByTestId('tile-period-spent-value')).toHaveTextContent('$120.50');
    expect(screen.getByTestId('tile-period-spent')).toHaveTextContent('24.1% of $500.00');
    expect(screen.getByTestId('tile-forecast-value')).toHaveTextContent('~$415.25');
    expect(screen.getByTestId('tile-allocated-value')).toHaveTextContent('$400.00');
    expect(screen.getByTestId('tile-allocated')).toHaveTextContent('$100.00 unallocated');
    expect(screen.getByTestId('tile-members-value')).toHaveTextContent('3 / 4');
    expect(screen.getByTestId('tile-cost-per-member-value')).toHaveTextContent('$43.58');
    expect(screen.getByTestId('api-spent')).toHaveTextContent('$100.50');
    expect(screen.getByTestId('chat-spent')).toHaveTextContent('$30.25');
    expect(screen.getByTestId('token-mix-prompt_tokens')).toHaveTextContent('6,000 (60.0%)');
    expect(screen.getByTestId('token-mix-cache_write_tokens')).toHaveTextContent('0 (0.0%)');
    expect(screen.queryByTestId('mixed-currency')).toBeNull();
  });

  it('stacks spend by model or by member, "other" last', async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    renderIt();
    expect(await screen.findByTestId('bar-chart')).toHaveTextContent('gpt-4o:2,1;Other:1,1');
    fireEvent.click(screen.getByTestId('stack-by-member'));
    expect(screen.getByTestId('bar-chart')).toHaveTextContent('Ada:3,2');
  });

  it('highlights members near or over their allocation', async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    renderIt();
    const ada = await screen.findByTestId('member-row-7');
    expect(ada).toHaveAttribute('data-allocation-state', 'near');
    expect(ada).toHaveTextContent('95.0%');
    expect(ada).toHaveTextContent('default');
    expect(ada).toHaveTextContent('72.7%');
    expect(screen.getByTestId('member-row-8')).toHaveAttribute('data-allocation-state', 'over');
    const cy = screen.getByTestId('member-row-9');
    expect(cy).toHaveAttribute('data-allocation-state', 'ok');
    expect(cy).toHaveTextContent('No limit');
    expect(cy).toHaveTextContent('Suspended');
    expect(cy).toHaveTextContent('Never');
  });

  it('lists models and the access snapshot', async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    renderIt();
    const models = await screen.findByTestId('models-table');
    expect(models).toHaveTextContent('gpt-4o');
    expect(models).toHaveTextContent('$100.00');
    expect(models).toHaveTextContent('$2.50');
    const access = screen.getByTestId('access-table');
    expect(within(access).getByText('OpenAI')).toBeInTheDocument();
    expect(within(access).getByText('Tool 4')).toBeInTheDocument();
    expect(access).toHaveTextContent('50');
  });

  it("opens a member's drill-down", async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    getProjectMemberUsage.mockResolvedValue(memberUsage);
    renderIt();
    fireEvent.click(await screen.findByTestId('member-row-8'));
    expect(await screen.findByTestId('member-allocation-value')).toHaveTextContent('$20.00');
    expect(getProjectMemberUsage).toHaveBeenCalledWith('3', 8, expect.objectContaining({ start_date: expect.any(String) }));
    expect(screen.getByTestId('member-period-spent-value')).toHaveTextContent('$25.50');
    expect(screen.getByTestId('member-period-spent')).toHaveTextContent('127.5% of the allocation');
    expect(screen.getByTestId('member-range-tokens-value')).toHaveTextContent('2,500');
    expect(screen.getByTestId('member-models-empty')).toBeInTheDocument();
    expect(screen.getByTestId('member-user-link')).toHaveAttribute('href', '/admin/users/8');
  });

  it('leaves out the user link for a caller without users read (a Lead or Coordinator)', async () => {
    mockCan.mockImplementation((perm) => perm !== 'users:read');
    getProjectOverview.mockResolvedValue(projectOverview);
    getProjectMemberUsage.mockResolvedValue(memberUsage);
    renderIt();
    fireEvent.click(await screen.findByTestId('member-row-8'));
    expect(await screen.findByTestId('member-allocation-value')).toHaveTextContent('$20.00');
    expect(screen.queryByTestId('member-user-link')).toBeNull();
  });

  it('does not stack a mixed-currency range, and warns', async () => {
    const mixedDay = { date: '2026-12-09', spent: { EUR: 1 }, requests: 1, total_tokens: 1 };
    getProjectOverview.mockResolvedValue({
      ...projectOverview,
      period: { ...projectOverview.period, mixed_currency: true, spent_by_currency: { USD: 3, EUR: 1 }, forecast: null },
      range: { ...projectOverview.range, spent: { USD: 3, EUR: 1 } },
      by_model_daily: [{ key: 'm', label: 'm', daily: [projectOverview.by_model_daily[0].daily[0], mixedDay] }],
      cost_per_active_member: { USD: 1, EUR: 0.33 },
    });
    renderIt();
    expect(await screen.findByTestId('mixed-currency')).toBeInTheDocument();
    expect(screen.getByTestId('tile-period-spent-value')).toHaveTextContent('EUR 1.00, USD 3.00');
    expect(screen.getByTestId('tile-forecast-value')).toHaveTextContent('—');
    expect(screen.getByTestId('spend-over-time-mixed')).toHaveTextContent('EUR 1.00, USD 2.00');
    expect(screen.queryByTestId('bar-chart')).toBeNull();
  });

  it('shows the empty states of a project without spend or members', async () => {
    getProjectOverview.mockResolvedValue({
      ...projectOverview,
      period: { ...projectOverview.period, spent: 0, spent_by_currency: {}, usage: 0, forecast: null, monthly_budget: null },
      range: { ...projectOverview.range, spent: {}, api_spent: {}, chat_spent: {}, prompt_tokens: 0, response_tokens: 0, cache_read_tokens: 0, total_tokens: 0 },
      by_model_daily: [],
      by_member_daily: [],
      members: [],
      models: [],
      access: [],
      cost_per_active_member: {},
      active_members: 0,
      total_members: 0,
    });
    renderIt();
    expect(await screen.findByTestId('spend-over-time-empty')).toBeInTheDocument();
    expect(screen.getByTestId('token-mix-empty')).toBeInTheDocument();
    expect(screen.getByTestId('models-table-empty')).toBeInTheDocument();
    expect(screen.getByTestId('tile-period-spent')).toHaveTextContent('No ceiling');
    expect(screen.getByTestId('tile-cost-per-member-value')).toHaveTextContent('—');
    expect(screen.getByText('No members yet.')).toBeInTheDocument();
  });

  it("exports the project's records", async () => {
    getProjectOverview.mockResolvedValue(projectOverview);
    renderIt();
    fireEvent.click(await screen.findByTestId('export-records'));
    expect(downloadRecords).toHaveBeenCalledWith(expect.objectContaining({ project_id: '3' }));
  });
});
