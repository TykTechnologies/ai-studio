import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectMembersTab from './ProjectMembersTab';
import {
  getProjectBudget,
  listProjectAgentMembers,
  listProjectMembers,
  removeProjectMember,
  updateProjectMember,
} from '../../services/projectsService';
import { getProjectOverview } from '../../services/projectGovernanceService';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  getProjectBudget: jest.fn(),
  listProjectAgentMembers: jest.fn(),
  listProjectMembers: jest.fn(),
  removeProjectMember: jest.fn(),
  updateProjectMember: jest.fn(),
}));
jest.mock('../../services/projectGovernanceService', () => ({ getProjectOverview: jest.fn() }));

const members = [
  {
    user_id: 11,
    name: 'Ada',
    email: 'ada@example.com',
    status: 'active',
    allocation: null,
    on_default: true,
    effective_allocation: 50,
    key_last_used_at: '2026-12-01T10:00:00Z',
    joined_at: '2026-11-01T10:00:00Z',
  },
  {
    user_id: 12,
    name: 'Bob',
    email: 'bob@example.com',
    status: 'suspended',
    allocation: 80,
    on_default: false,
    effective_allocation: 80,
    key_last_used_at: null,
    joined_at: '2026-11-02T10:00:00Z',
  },
  { user_id: 13, name: 'Cy', email: 'cy@example.com', status: 'removed', on_default: true, effective_allocation: 50 },
];

const renderTab = (props) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectMembersTab projectId="5" {...props} />
    </ThemeProvider>
  );

describe('ProjectMembersTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    listProjectMembers.mockResolvedValue(members);
    listProjectAgentMembers.mockResolvedValue([]);
    getProjectBudget.mockResolvedValue({
      spent_by_currency: { USD: 12 },
      members: [{ user_id: 11, spent: 12.5 }],
    });
    getProjectOverview.mockResolvedValue({ members: [{ user_id: 11, range: { last_active: '2026-12-02T10:00:00Z' } }] });
  });

  it('lists members with allocation, spend and status; removed ones on request', async () => {
    renderTab({ canManage: true, canAllocate: true });
    const ada = await screen.findByTestId('project-member-11');
    expect(within(ada).getByTestId('project-member-allocation-11')).toHaveTextContent('project default');
    await waitFor(() => expect(ada).toHaveTextContent('$12.50'));
    expect(screen.getByTestId('project-member-allocation-12')).toHaveTextContent('own allocation');
    expect(screen.getByTestId('project-member-status-12')).toHaveTextContent('Suspended');
    expect(screen.queryByTestId('project-member-13')).toBeNull();
    fireEvent.click(screen.getByLabelText('Show removed members (1)'));
    expect(screen.getByTestId('project-member-13')).toBeInTheDocument();
  });

  it('lets a Coordinator suspend, reactivate and remove but not allocate', async () => {
    updateProjectMember.mockResolvedValue({});
    removeProjectMember.mockResolvedValue({});
    renderTab({ canManage: true, canAllocate: false });
    await screen.findByTestId('project-member-11');
    expect(screen.getByTestId('project-members-no-allocation')).toBeInTheDocument();
    expect(screen.queryByTestId('member-allocate-11')).toBeNull();

    fireEvent.click(screen.getByTestId('member-suspend-11'));
    fireEvent.click(screen.getByRole('button', { name: 'Suspend' }));
    await waitFor(() => expect(updateProjectMember).toHaveBeenCalledWith('5', 11, { status: 'suspended' }));

    fireEvent.click(screen.getByTestId('member-reactivate-12'));
    await waitFor(() => expect(updateProjectMember).toHaveBeenCalledWith('5', 12, { status: 'active' }));

    fireEvent.click(screen.getByTestId('member-remove-12'));
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
    await waitFor(() => expect(removeProjectMember).toHaveBeenCalledWith('5', 12));
  });

  it('lets a Lead set and drop a member allocation', async () => {
    updateProjectMember.mockResolvedValue({});
    renderTab({ canManage: true, canAllocate: true });
    fireEvent.click(await screen.findByTestId('member-allocate-12'));
    expect(screen.getByTestId('member-allocation-amount')).toHaveValue(80);
    fireEvent.change(screen.getByTestId('member-allocation-amount'), { target: { value: '120' } });
    fireEvent.click(screen.getByTestId('member-allocation-save'));
    await waitFor(() => expect(updateProjectMember).toHaveBeenCalledWith('5', 12, { allocation: 120 }));

    fireEvent.click(await screen.findByTestId('member-allocate-11'));
    fireEvent.click(screen.getByTestId('member-allocation-save'));
    await waitFor(() => expect(updateProjectMember).toHaveBeenCalledWith('5', 11, { use_default: true }));
  });

  it('shows no actions to a reader', async () => {
    renderTab({ canManage: false, canAllocate: false });
    await screen.findByTestId('project-member-11');
    expect(screen.getByTestId('project-members-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('member-suspend-11')).toBeNull();
    expect(screen.queryByTestId('member-remove-11')).toBeNull();
  });

  it('shows a refusal from the server', async () => {
    updateProjectMember.mockRejectedValue(new Error('a Project Coordinator suspends and reactivates members'));
    renderTab({ canManage: true, canAllocate: false });
    fireEvent.click(await screen.findByTestId('member-reactivate-12'));
    expect(await screen.findByTestId('project-members-message')).toHaveTextContent('suspends and reactivates');
  });
});
