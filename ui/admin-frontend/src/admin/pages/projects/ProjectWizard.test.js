import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectWizard, { budgetAttributes, parseEmails } from './ProjectWizard';
import { listAll } from '../../utils/listAll';
import {
  createProject,
  createProjectInvite,
  previewProjectAssets,
  setProjectAssets,
  setProjectRoles,
  updateProject,
} from '../../services/projectsService';

import apiClient from '../../utils/apiClient';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  createProject: jest.fn(),
  createProjectInvite: jest.fn(),
  previewProjectAssets: jest.fn(),
  setProjectAssets: jest.fn(),
  setProjectRoles: jest.fn(),
  updateProject: jest.fn(),
}));
jest.mock('../../utils/apiClient', () => ({ __esModule: true, default: { get: jest.fn(), patch: jest.fn() } }));
jest.mock('../../utils/listAll', () => ({ listAll: jest.fn() }));
jest.mock('../../components/workspaces/WorkspaceSelect', () => () => null);
jest.mock('../../components/projects/ProjectRolesField', () => ({
  __esModule: true,
  default: () => null,
  roleCandidates: (rows) => rows || [],
}));
jest.mock('../../components/projects/useProjectAssetOptions', () => ({
  __esModule: true,
  default: () => ({ options: { llm: [{ id: '1', name: 'GPT', privacy_score: 50 }] }, loading: false }),
}));

const renderWizard = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter>
        <ProjectWizard />
      </MemoryRouter>
    </ThemeProvider>
  );

const fillDetails = () => {
  fireEvent.change(screen.getByTestId('project-name'), { target: { value: 'Atlas' } });
  fireEvent.change(screen.getByTestId('project-budget-code'), { target: { value: 'CC-1001' } });
};

describe('ProjectWizard helpers', () => {
  it('parses invite emails on commas, spaces and new lines, lower-cased and deduplicated', () => {
    expect(parseEmails('A@x.com, b@x.com\nb@x.com;c@x.com  ')).toEqual(['a@x.com', 'b@x.com', 'c@x.com']);
    expect(parseEmails('')).toEqual([]);
  });

  it('clears an empty ceiling and allocation, and sets given ones', () => {
    expect(budgetAttributes({ monthly_budget: null, budget_period: '', enforcement: 'alert_only', default_member_allocation: null })).toEqual({
      clear_monthly_budget: true,
      budget_period: '',
      enforcement: 'alert_only',
      clear_default_member_allocation: true,
    });
    const set = budgetAttributes({ monthly_budget: '500', budget_period: 'quarterly', enforcement: 'hard_block', default_member_allocation: 50 });
    expect(set).toMatchObject({ monthly_budget: 500, budget_period: 'quarterly', enforcement: 'hard_block', default_member_allocation: 50 });
    expect(set.budget_start_date).toEqual(expect.any(String));
  });
});

describe('ProjectWizard', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    listAll.mockResolvedValue({ data: { data: [] } });
    createProject.mockResolvedValue({ id: '9' });
    setProjectRoles.mockResolvedValue([]);
    previewProjectAssets.mockResolvedValue({ member_apps: 0, edge_apps: 0, added: [], removed: [] });
    setProjectAssets.mockResolvedValue([]);
    updateProject.mockResolvedValue({ id: '9' });
    createProjectInvite.mockResolvedValue({});
  });

  it('does not create a project without a name and budget code', async () => {
    renderWizard();
    fireEvent.click(screen.getByTestId('wizard-save-details'));
    expect(await screen.findByText('Name is required')).toBeInTheDocument();
    expect(screen.getByText('Budget code is required')).toBeInTheDocument();
    expect(createProject).not.toHaveBeenCalled();
  });

  it('shows a taken budget code on the field', async () => {
    createProject.mockRejectedValueOnce(Object.assign(new Error('budget code CC-1001 is taken'), { status: 409 }));
    renderWizard();
    fillDetails();
    fireEvent.click(screen.getByTestId('wizard-save-details'));
    expect(await screen.findByText('budget code CC-1001 is taken')).toBeInTheDocument();
    expect(screen.getByTestId('wizard-step-details')).toBeInTheDocument();
  });

  it('shows the Enterprise badge when projects are not licensed', async () => {
    createProject.mockRejectedValueOnce(Object.assign(new Error('enterprise'), { isEnterpriseFeature: true }));
    renderWizard();
    fillDetails();
    fireEvent.click(screen.getByTestId('wizard-save-details'));
    await waitFor(() => expect(screen.queryByTestId('wizard-step-details')).toBeNull());
    expect(screen.queryByTestId('project-wizard-stepper')).toBeNull();
  });

  it('creates the project, checks the assets live, saves the budget and sends invites', async () => {
    renderWizard();
    fillDetails();
    fireEvent.click(screen.getByTestId('wizard-save-details'));

    expect(await screen.findByTestId('wizard-step-assets')).toBeInTheDocument();
    expect(createProject).toHaveBeenCalledWith({ name: 'Atlas', budget_code: 'CC-1001', description: '' });
    expect(setProjectRoles).toHaveBeenCalledWith('9', []);

    // The live preview's refusal shows while picking.
    previewProjectAssets.mockRejectedValue(new Error('Data source Wiki has a higher privacy level than model provider GPT'));
    fireEvent.click(screen.getByRole('button', { name: 'Back' }));
    fireEvent.click(await screen.findByTestId('wizard-save-details'));
    expect(await screen.findByTestId('wizard-step-assets')).toBeInTheDocument();
    expect(createProject).toHaveBeenCalledTimes(1);
    expect(updateProject).toHaveBeenCalledWith('9', { name: 'Atlas', budget_code: 'CC-1001', description: '' });
    expect(await screen.findByTestId('project-asset-error', {}, { timeout: 2000 })).toHaveTextContent('higher privacy level');

    fireEvent.click(screen.getByTestId('wizard-save-assets'));
    expect(await screen.findByTestId('wizard-step-budget')).toBeInTheDocument();
    expect(setProjectAssets).toHaveBeenCalledWith('9', []);

    // The ceiling's help follows the setting next to it.
    const choose = (box, option) => {
      fireEvent.mouseDown(screen.getByRole('combobox', { name: box }));
      fireEvent.click(screen.getByRole('option', { name: option }));
    };
    choose(/^Project budget/, 'Fixed amount');
    expect(screen.getByTestId('project-ceiling-help')).toHaveTextContent('no requests are refused');
    choose('At the ceiling', 'Block requests');
    expect(screen.getByTestId('project-ceiling-help')).toHaveTextContent('requests are refused');
    expect(screen.getByTestId('project-ceiling-help')).not.toHaveTextContent('no requests');
    choose('At the ceiling', 'Alert only');
    choose(/^Project budget/, 'No ceiling');

    fireEvent.click(screen.getByTestId('wizard-save-budget'));
    expect(await screen.findByTestId('wizard-step-invite')).toBeInTheDocument();
    expect(updateProject).toHaveBeenLastCalledWith('9', {
      clear_monthly_budget: true,
      budget_period: '',
      enforcement: 'alert_only',
      clear_default_member_allocation: true,
    });

    createProjectInvite.mockResolvedValueOnce({}).mockRejectedValueOnce(new Error('already a member'));
    fireEvent.change(screen.getByTestId('invite-emails'), { target: { value: 'a@x.com, b@x.com' } });
    fireEvent.click(screen.getByTestId('wizard-send-invites'));
    expect(await screen.findByTestId('invite-results')).toHaveTextContent('Invited a@x.com');
    expect(screen.getByTestId('invite-results')).toHaveTextContent('b@x.com: already a member');
    expect(createProjectInvite).toHaveBeenCalledWith('9', { email: 'a@x.com' });
    expect(createProjectInvite).toHaveBeenCalledWith('9', { email: 'b@x.com' });
    // The failed address stays for another try.
    expect(screen.getByTestId('invite-emails')).toHaveValue('b@x.com');
  });

  it('saves the alert thresholds with the budget, and stays on the step when they are refused', async () => {
    const settings = (alert_thresholds) => ({
      data: { data: { alert_thresholds, default_alert_thresholds: [80, 100], applied: true } },
    });
    apiClient.get.mockResolvedValue(settings([]));
    renderWizard();
    fillDetails();
    fireEvent.click(screen.getByTestId('wizard-save-details'));
    fireEvent.click(await screen.findByTestId('wizard-save-assets'));
    await screen.findByTestId('wizard-step-budget');
    expect(screen.queryByTestId('budget-alert-thresholds')).toBeNull();
    fireEvent.mouseDown(screen.getByRole('combobox', { name: /^Project budget/ }));
    fireEvent.click(screen.getByRole('option', { name: 'Fixed amount' }));
    fireEvent.change(await screen.findByTestId('budget-alert-thresholds'), { target: { value: '50' } });

    apiClient.patch.mockRejectedValueOnce(new Error('refused'));
    fireEvent.click(screen.getByTestId('wizard-save-budget'));
    expect(await screen.findByText(/its alert thresholds are not: refused/)).toBeInTheDocument();
    apiClient.patch.mockResolvedValueOnce(settings([50]));
    fireEvent.click(screen.getByTestId('wizard-save-budget'));
    expect(await screen.findByTestId('wizard-step-invite')).toBeInTheDocument();
    expect(apiClient.patch).toHaveBeenLastCalledWith('/projects/9/budget-settings', { alert_thresholds: [50] });
  });
});
