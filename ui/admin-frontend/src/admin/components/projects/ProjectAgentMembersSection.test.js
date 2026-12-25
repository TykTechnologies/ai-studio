import React from 'react';
import { render, screen, fireEvent, waitFor, within, act } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectAgentMembersSection from './ProjectAgentMembersSection';
import { classifyAuthError, EnterpriseFeatureError } from '../../utils/apiErrors';
import {
  addProjectAgentMember,
  listProjectAgentMembers,
  removeProjectAgentMember,
  updateProjectAgentMember,
} from '../../services/projectsService';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  addProjectAgentMember: jest.fn(),
  listProjectAgentMembers: jest.fn(),
  removeProjectAgentMember: jest.fn(),
  updateProjectAgentMember: jest.fn(),
}));

const agents = [
  { app_id: 21, name: 'Fleet bot', agent_type: 'coding', agent_status: 'active', status: 'active', on_default: true, effective_allocation: 50, joined_at: '2026-11-01T10:00:00Z' },
  { app_id: 22, name: 'Night bot', agent_type: 'support', agent_status: 'suspended', status: 'suspended', allocation: 80, on_default: false, effective_allocation: 80 },
  { app_id: 23, name: 'New client', agent_type: '', agent_status: 'suspended', status: 'pending', on_default: true, effective_allocation: 50 },
  { app_id: 24, name: 'Old bot', agent_type: 'coding', agent_status: 'revoked', status: 'removed', on_default: true, effective_allocation: 50 },
];

const renderSection = (props) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectAgentMembersSection projectId="5" formatAmount={(v) => `$${v}`} {...props} />
    </ThemeProvider>
  );

describe('ProjectAgentMembersSection', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    listProjectAgentMembers.mockResolvedValue(agents);
  });

  it('lists agents with type, status and allocation; removed ones on request', async () => {
    renderSection({ canManage: true, canAllocate: true });
    const fleet = await screen.findByTestId('agent-member-21');
    expect(fleet).toHaveTextContent('Fleet bot');
    expect(fleet).toHaveTextContent('coding');
    expect(within(fleet).getByTestId('agent-member-allocation-21')).toHaveTextContent('$50');
    expect(within(fleet).getByTestId('agent-member-allocation-21')).toHaveTextContent('project default');
    expect(screen.getByTestId('agent-member-allocation-22')).toHaveTextContent('own allocation');
    expect(screen.getByTestId('agent-member-status-22')).toHaveTextContent('Suspended');
    expect(screen.getByTestId('agent-member-status-23')).toHaveTextContent('Pending approval');
    expect(screen.queryByTestId('agent-member-24')).toBeNull();
    fireEvent.click(screen.getByLabelText('Show removed agents (1)'));
    expect(screen.getByTestId('agent-member-24')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-member-remove-24')).toBeNull();
  });

  it('is not shown in the Community Edition', async () => {
    // What the apiClient interceptor throws for a 402.
    const err = classifyAuthError({ response: { status: 402, data: { errors: [{ detail: 'Enterprise feature' }] } } });
    expect(err).toBeInstanceOf(EnterpriseFeatureError);
    listProjectAgentMembers.mockRejectedValue(err);
    const { container } = renderSection({ canManage: true, canAllocate: true });
    await waitFor(() => expect(listProjectAgentMembers).toHaveBeenCalled());
    // The section renders nothing while it loads; let the refusal settle first.
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(screen.queryByText('Enterprise feature')).toBeNull();
    expect(container).toBeEmptyDOMElement();
  });

  it('shows a load error', async () => {
    listProjectAgentMembers.mockRejectedValue(new Error('boom'));
    renderSection({ canManage: true });
    expect(await screen.findByText('boom')).toBeInTheDocument();
  });

  it('lets a Coordinator suspend, reactivate, remove and reject but not allocate', async () => {
    updateProjectAgentMember.mockResolvedValue({});
    removeProjectAgentMember.mockResolvedValue({});
    renderSection({ canManage: true, canAllocate: false });
    await screen.findByTestId('agent-member-21');
    expect(screen.queryByTestId('agent-member-allocate-21')).toBeNull();

    fireEvent.click(screen.getByTestId('agent-member-suspend-21'));
    fireEvent.click(screen.getByRole('button', { name: 'Suspend' }));
    await waitFor(() => expect(updateProjectAgentMember).toHaveBeenCalledWith('5', 21, { status: 'suspended' }));

    fireEvent.click(screen.getByTestId('agent-member-reactivate-22'));
    await waitFor(() => expect(updateProjectAgentMember).toHaveBeenCalledWith('5', 22, { status: 'active' }));

    // A pending agent is approved from the token binding approvals: here it
    // can only be rejected.
    expect(screen.queryByTestId('agent-member-reactivate-23')).toBeNull();
    expect(screen.queryByTestId('agent-member-suspend-23')).toBeNull();
    fireEvent.click(screen.getByTestId('agent-member-remove-23'));
    expect(screen.getByText(/its key or client is refused from now on/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Reject' }));
    await waitFor(() => expect(removeProjectAgentMember).toHaveBeenCalledWith('5', 23));
    expect(await screen.findByTestId('agent-members-message')).toHaveTextContent('New client rejected');

    fireEvent.click(screen.getByTestId('agent-member-remove-22'));
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
    await waitFor(() => expect(removeProjectAgentMember).toHaveBeenCalledWith('5', 22));
  });

  it('lets a Lead set and drop an agent allocation', async () => {
    updateProjectAgentMember.mockResolvedValue({});
    renderSection({ canManage: true, canAllocate: true });
    fireEvent.click(await screen.findByTestId('agent-member-allocate-22'));
    expect(screen.getByTestId('agent-member-allocation-amount')).toHaveValue(80);
    fireEvent.change(screen.getByTestId('agent-member-allocation-amount'), { target: { value: '120' } });
    fireEvent.click(screen.getByTestId('agent-member-allocation-save'));
    await waitFor(() => expect(updateProjectAgentMember).toHaveBeenCalledWith('5', 22, { allocation: 120 }));

    fireEvent.click(await screen.findByTestId('agent-member-allocate-21'));
    fireEvent.click(screen.getByTestId('agent-member-allocation-save'));
    await waitFor(() => expect(updateProjectAgentMember).toHaveBeenCalledWith('5', 21, { use_default: true }));
    expect(screen.queryByTestId('agent-member-allocate-23')).toBeNull();
  });

  it('adds an agent, with an allocation only for a Lead', async () => {
    addProjectAgentMember.mockResolvedValue({ app_id: 30 });
    renderSection({ canManage: true, canAllocate: true });
    fireEvent.click(await screen.findByTestId('agent-member-add'));
    expect(screen.getByTestId('agent-member-add-save')).toBeDisabled();
    fireEvent.change(screen.getByTestId('agent-member-name'), { target: { value: ' Docs bot ' } });
    fireEvent.change(screen.getByTestId('agent-member-type'), { target: { value: 'docs' } });
    fireEvent.mouseDown(screen.getByTestId('agent-member-assurance'));
    fireEvent.click(await screen.findByRole('option', { name: 'Attested' }));
    fireEvent.change(screen.getByTestId('agent-member-new-allocation-mode'), { target: { value: 'amount' } });
    fireEvent.change(screen.getByTestId('agent-member-new-allocation-amount'), { target: { value: '30' } });
    fireEvent.click(screen.getByTestId('agent-member-add-save'));
    await waitFor(() =>
      expect(addProjectAgentMember).toHaveBeenCalledWith('5', {
        name: 'Docs bot',
        agent_type: 'docs',
        min_assurance: 'attested',
        allocation: 30,
      })
    );
    await waitFor(() => expect(screen.queryByTestId('agent-member-add-dialog')).toBeNull());
    expect(listProjectAgentMembers).toHaveBeenCalledTimes(2);
  });

  it('adds an agent on the default allocation for a Coordinator, and keeps the dialog on a refusal', async () => {
    const err = new Error('license limit reached');
    addProjectAgentMember.mockRejectedValue(err);
    renderSection({ canManage: true, canAllocate: false });
    fireEvent.click(await screen.findByTestId('agent-member-add'));
    expect(screen.queryByTestId('agent-member-new-allocation-mode')).toBeNull();
    fireEvent.change(screen.getByTestId('agent-member-name'), { target: { value: 'Bot' } });
    fireEvent.click(screen.getByTestId('agent-member-add-save'));
    await waitFor(() =>
      expect(addProjectAgentMember).toHaveBeenCalledWith('5', { name: 'Bot', agent_type: '', min_assurance: '' })
    );
    expect(await screen.findByTestId('agent-members-message')).toHaveTextContent('license limit reached');
    expect(screen.getByTestId('agent-member-add-dialog')).toBeInTheDocument();
  });

  it('shows no actions to a reader', async () => {
    renderSection({ canManage: false, canAllocate: false });
    await screen.findByTestId('agent-member-21');
    expect(screen.queryByTestId('agent-member-add')).toBeNull();
    expect(screen.queryByTestId('agent-member-suspend-21')).toBeNull();
    expect(screen.queryByTestId('agent-member-remove-21')).toBeNull();
  });
});
