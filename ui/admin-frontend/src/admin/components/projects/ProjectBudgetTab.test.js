import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectBudgetTab, { budgetChanges } from './ProjectBudgetTab';
import { getProjectBudget, resetProjectBudget, updateProject } from '../../services/projectsService';
import apiClient from '../../utils/apiClient';

jest.mock('../../utils/apiClient', () => ({ __esModule: true, default: { get: jest.fn(), patch: jest.fn(), put: jest.fn() } }));
jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  getProjectBudget: jest.fn(),
  resetProjectBudget: jest.fn(),
  updateProject: jest.fn(),
}));

// A hard-blocking project over its ceiling and over-allocated (seeded fixture).
const blocking = {
  project_id: 5,
  monthly_budget: 100,
  budget_period: '',
  enforcement: 'hard_block',
  default_member_allocation: 60,
  period_start: '2026-12-01T00:00:00Z',
  period_end: '2027-01-01T00:00:00Z',
  spent: 104,
  chat_spent: 4,
  spent_by_currency: { USD: 104 },
  mixed_currency: false,
  usage: 104,
  allocated: 140,
  unallocated: -40,
  over_budget: true,
  over_allocated: true,
  blocking: true,
  members: [
    { user_id: 11, name: 'Ada', status: 'active', allocation: 60, on_default: true, spent: 59, member_usage: 98.3 },
    { user_id: 12, name: 'Bob', status: 'suspended', allocation: 80, on_default: false, spent: 45, member_usage: 56.25 },
  ],
};

const renderTab = (props) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectBudgetTab projectId="5" {...props} />
    </ThemeProvider>
  );

describe('budgetChanges', () => {
  const before = { monthly_budget: 100, budget_period: '', enforcement: 'alert_only', default_member_allocation: 60 };

  it('sends only what changed', () => {
    expect(budgetChanges(before, { ...before, enforcement: 'hard_block' }, true)).toEqual({ enforcement: 'hard_block' });
    expect(budgetChanges(before, { ...before, monthly_budget: null, default_member_allocation: null }, true)).toEqual({
      clear_monthly_budget: true,
      clear_default_member_allocation: true,
    });
  });

  it('sends a Lead only the default allocation', () => {
    expect(budgetChanges(before, { ...before, monthly_budget: 500, default_member_allocation: 70 }, false)).toEqual({
      default_member_allocation: 70,
    });
  });
});

describe('ProjectBudgetTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    getProjectBudget.mockResolvedValue(blocking);
  });

  it('flags a blocking, over-allocated project and highlights members near their allocation', async () => {
    renderTab({ canEditBudget: true, canAllocate: true });
    expect(await screen.findByTestId('project-budget-blocking')).toBeInTheDocument();
    expect(screen.queryByTestId('project-budget-over')).toBeNull();
    expect(screen.getByTestId('project-budget-over-allocated')).toHaveTextContent('$40.00 more than the ceiling');
    expect(screen.getByTestId('budget-tile-spent-value')).toHaveTextContent('$104.00');
    expect(screen.getByTestId('budget-tile-allocated')).toHaveTextContent('$40.00 over the ceiling');
    expect(screen.getByTestId('budget-member-11')).toHaveAttribute('data-allocation-state', 'near');
    expect(screen.getByTestId('budget-member-12')).toHaveAttribute('data-allocation-state', 'ok');
  });

  it('shows an alert-only project over its ceiling as a warning', async () => {
    getProjectBudget.mockResolvedValue({ ...blocking, enforcement: 'alert_only', blocking: false, over_allocated: false });
    renderTab({ canEditBudget: true, canAllocate: true });
    expect(await screen.findByTestId('project-budget-over')).toBeInTheDocument();
    expect(screen.queryByTestId('project-budget-blocking')).toBeNull();
    expect(screen.queryByTestId('project-budget-over-allocated')).toBeNull();
  });

  it('lets an administrator change the enforcement and reset the period', async () => {
    updateProject.mockResolvedValue({});
    resetProjectBudget.mockResolvedValue({ ...blocking, spent: 0, usage: 0, blocking: false, over_budget: false });
    renderTab({ canEditBudget: true, canAllocate: true });
    await screen.findByTestId('project-budget-tab');
    expect(screen.getByTestId('budget-save')).toBeDisabled();
    const allocationHelp = screen.getByTestId('budget-allocation-help').textContent;
    expect(screen.getByTestId('budget-ceiling-help')).toHaveTextContent('Requests are refused once');
    fireEvent.mouseDown(screen.getByRole('combobox', { name: 'At the ceiling' }));
    fireEvent.click(await screen.findByRole('option', { name: 'Alert only' }));
    expect(screen.getByTestId('budget-ceiling-help')).toHaveTextContent('Alerts only: requests are not refused');
    expect(screen.getByTestId('budget-allocation-help')).toHaveTextContent(allocationHelp);
    fireEvent.click(screen.getByTestId('budget-save'));
    await waitFor(() => expect(updateProject).toHaveBeenCalledWith('5', { enforcement: 'alert_only' }));

    fireEvent.click(screen.getByTestId('budget-reset'));
    fireEvent.click(screen.getByRole('button', { name: 'Reset period' }));
    await waitFor(() => expect(resetProjectBudget).toHaveBeenCalledWith('5'));
    await waitFor(() => expect(screen.queryByTestId('project-budget-blocking')).toBeNull());
  });

  it('lets a Lead change only the default allocation', async () => {
    updateProject.mockResolvedValue({});
    renderTab({ canEditBudget: false, canAllocate: true });
    await screen.findByTestId('project-budget-lead');
    expect(screen.getByTestId('budget-ceiling-amount')).toBeDisabled();
    expect(screen.getByRole('combobox', { name: 'At the ceiling' })).toHaveAttribute('aria-disabled', 'true');
    expect(screen.queryByTestId('budget-reset')).toBeNull();
    fireEvent.change(screen.getByTestId('budget-allocation-amount'), { target: { value: '75' } });
    fireEvent.click(screen.getByTestId('budget-save'));
    await waitFor(() => expect(updateProject).toHaveBeenCalledWith('5', { default_member_allocation: 75 }));
  });

  it('is read-only for a Coordinator', async () => {
    renderTab({ canEditBudget: false, canAllocate: false });
    await screen.findByTestId('project-budget-readonly');
    expect(screen.getByTestId('budget-allocation-amount')).toBeDisabled();
    expect(screen.queryByTestId('budget-save')).toBeNull();
    expect(screen.queryByTestId('budget-reset')).toBeNull();
  });
});

describe('ProjectBudgetTab alert thresholds', () => {
  const settings = (alert_thresholds) => ({
    data: { data: { alert_thresholds, default_alert_thresholds: [80, 100], applied: true } },
  });

  beforeEach(() => {
    jest.clearAllMocks();
    getProjectBudget.mockResolvedValue(blocking);
    apiClient.get.mockResolvedValue(settings([]));
  });

  it('shows the default when unset, and saves only the thresholds when only they changed', async () => {
    renderTab({ canEditBudget: true, canAllocate: true });
    const field = await screen.findByTestId('budget-alert-thresholds');
    expect(field).toHaveValue('');
    expect(screen.getByText(/Leads and Coordinators at 80% and 100%\./)).toBeInTheDocument();
    expect(screen.getByTestId('budget-save')).toBeDisabled();

    fireEvent.change(field, { target: { value: '0' } });
    expect(screen.getByTestId('budget-save')).toBeDisabled();
    fireEvent.change(field, { target: { value: '50, 90' } });
    apiClient.patch.mockResolvedValue(settings([50, 90]));
    fireEvent.click(screen.getByTestId('budget-save'));
    expect(await screen.findByText(/Leads and Coordinators at 50% and 90%\./)).toBeInTheDocument();
    expect(apiClient.patch).toHaveBeenCalledWith('/projects/5/budget-settings', { alert_thresholds: [50, 90] });
    expect(updateProject).not.toHaveBeenCalled();
    expect(await screen.findByTestId('project-budget-message')).toHaveTextContent('Budget saved');
  });

  it('is read-only for a Lead', async () => {
    renderTab({ canEditBudget: false, canAllocate: true });
    expect(await screen.findByTestId('budget-alert-thresholds')).toBeDisabled();
  });

  it('says so when the thresholds are refused', async () => {
    renderTab({ canEditBudget: true, canAllocate: true });
    fireEvent.change(await screen.findByTestId('budget-alert-thresholds'), { target: { value: '50' } });
    apiClient.patch.mockRejectedValue({ response: { data: { errors: [{ detail: 'refused' }] } } });
    fireEvent.click(screen.getByTestId('budget-save'));
    expect(await screen.findByTestId('project-budget-message')).toHaveTextContent('The alert thresholds were not saved: refused');
  });
});

describe('session spend cap', () => {
  const caps = (list) => ({ data: { data: { caps: list, some_edges_without_session_caps: false } } });
  const CAP = 'Spend cap per coding session';

  beforeEach(() => {
    jest.clearAllMocks();
    getProjectBudget.mockResolvedValue(blocking);
    apiClient.get.mockImplementation(async (path) => (path === '/projects/5/session-caps' ? caps([{ amount: 5 }]) : { data: {} }));
  });

  it('saves only the cap when only it changed, and says when it is refused', async () => {
    renderTab({ canEditBudget: true, canAllocate: true });
    fireEvent.change(await screen.findByLabelText(CAP), { target: { value: '0' } });
    expect(screen.getByTestId('budget-save')).toBeDisabled();
    fireEvent.change(screen.getByLabelText(CAP), { target: { value: '7' } });
    apiClient.put.mockRejectedValueOnce({ response: { data: { errors: [{ detail: 'refused' }] } } }).mockResolvedValueOnce(caps([{ amount: 7 }]));
    fireEvent.click(screen.getByTestId('budget-save'));
    expect(await screen.findByTestId('project-budget-message')).toHaveTextContent('The session spend cap was not saved: refused');
    fireEvent.click(screen.getByTestId('budget-save'));
    await waitFor(() => expect(screen.getByTestId('project-budget-message')).toHaveTextContent('Budget saved'));
    expect(apiClient.put).toHaveBeenLastCalledWith('/projects/5/session-caps', { caps: [{ amount: 7 }] });
    expect(updateProject).not.toHaveBeenCalled();
  });

  it('is read-only for a Lead', async () => {
    renderTab({ canEditBudget: false, canAllocate: true });
    expect(await screen.findByLabelText(CAP)).toBeDisabled();
  });
});
