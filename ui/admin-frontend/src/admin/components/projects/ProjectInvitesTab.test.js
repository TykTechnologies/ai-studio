import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectInvitesTab from './ProjectInvitesTab';
import {
  createProjectInvite,
  listProjectInvites,
  resendProjectInvite,
  revokeProjectInvite,
} from '../../services/projectsService';
import { listAll } from '../../utils/listAll';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  createProjectInvite: jest.fn(),
  listProjectInvites: jest.fn(),
  resendProjectInvite: jest.fn(),
  revokeProjectInvite: jest.fn(),
}));
jest.mock('../../utils/apiClient', () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock('../../utils/listAll', () => ({ listAll: jest.fn() }));

const pending = {
  id: 7,
  user_id: 11,
  user_name: 'Ada',
  user_email: 'ada@example.com',
  email: '',
  status: 'pending',
  allocation: null,
  invited_by_name: 'Admin',
  created_at: '2026-12-01T10:00:00Z',
  expires_at: '2026-12-15T10:00:00Z',
};
const byEmail = { ...pending, id: 8, user_id: null, user_name: '', user_email: '', email: 'new@example.com', allocation: 25 };

const renderTab = (props) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectInvitesTab projectId="5" {...props} />
    </ThemeProvider>
  );

describe('ProjectInvitesTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    listProjectInvites.mockResolvedValue([pending, byEmail]);
    listAll.mockRejectedValue(Object.assign(new Error('forbidden'), { status: 403 }));
  });

  it('lists pending invites first and filters by status', async () => {
    renderTab({ canManage: true });
    expect(await screen.findByTestId('project-invite-7')).toHaveTextContent('Ada');
    expect(listProjectInvites).toHaveBeenCalledWith('5', 'pending');
    expect(screen.getByTestId('project-invite-8')).toHaveTextContent('new@example.com');
    expect(screen.getByTestId('project-invite-8')).toHaveTextContent('no account yet');
    expect(screen.getByTestId('project-invite-8')).toHaveTextContent('$25.00');

    listProjectInvites.mockResolvedValue([{ ...pending, status: 'expired' }]);
    fireEvent.click(screen.getByTestId('invite-filter-expired'));
    await waitFor(() => expect(listProjectInvites).toHaveBeenCalledWith('5', 'expired'));
    expect(await screen.findByTestId('project-invite-status-7')).toHaveTextContent('expired');
    expect(screen.queryByTestId('invite-resend-7')).toBeNull();
  });

  it('resends and revokes a pending invite', async () => {
    resendProjectInvite.mockResolvedValue({});
    revokeProjectInvite.mockResolvedValue({});
    renderTab({ canManage: true });
    fireEvent.click(await screen.findByTestId('invite-resend-7'));
    await waitFor(() => expect(resendProjectInvite).toHaveBeenCalledWith(7));
    expect(await screen.findByTestId('project-invites-message')).toHaveTextContent('sent again');

    fireEvent.click(screen.getByTestId('invite-revoke-8'));
    fireEvent.click(screen.getByRole('button', { name: 'Revoke' }));
    await waitFor(() => expect(revokeProjectInvite).toHaveBeenCalledWith(8));
  });

  it('lets a Coordinator invite by email at the default allocation', async () => {
    createProjectInvite.mockResolvedValue({});
    renderTab({ canManage: true, canAllocate: false });
    fireEvent.click(await screen.findByTestId('invite-people'));
    expect(screen.getByTestId('invite-dialog-default-allocation')).toBeInTheDocument();
    expect(screen.queryByTestId('invite-dialog-allocation-mode')).toBeNull();
    fireEvent.change(screen.getByTestId('invite-dialog-emails'), { target: { value: 'A@x.com, b@x.com' } });
    fireEvent.click(screen.getByTestId('invite-dialog-send'));
    await waitFor(() => expect(createProjectInvite).toHaveBeenCalledTimes(2));
    expect(createProjectInvite).toHaveBeenCalledWith('5', { email: 'a@x.com', expires_in_days: 14 });
    expect(await screen.findByTestId('invite-dialog-results')).toHaveTextContent('Invited b@x.com');
  });

  it('sends a Lead allocation with the invite and reports a refusal', async () => {
    createProjectInvite.mockRejectedValueOnce(new Error('already a member'));
    renderTab({ canManage: true, canAllocate: true });
    fireEvent.click(await screen.findByTestId('invite-people'));
    fireEvent.change(screen.getByTestId('invite-dialog-emails'), { target: { value: 'c@x.com' } });
    fireEvent.mouseDown(screen.getByRole('combobox', { name: 'Allocation' }));
    fireEvent.click(await screen.findByRole('option', { name: 'Fixed amount' }));
    fireEvent.change(screen.getByTestId('invite-dialog-allocation-amount'), { target: { value: '40' } });
    fireEvent.change(screen.getByTestId('invite-dialog-days'), { target: { value: '30' } });
    fireEvent.click(screen.getByTestId('invite-dialog-send'));
    await waitFor(() =>
      expect(createProjectInvite).toHaveBeenCalledWith('5', { email: 'c@x.com', expires_in_days: 30, allocation: 40 })
    );
    expect(await screen.findByTestId('invite-dialog-results')).toHaveTextContent('c@x.com: already a member');
  });

  it('shows no actions to a reader and no invite button on an archived project', async () => {
    const { unmount } = renderTab({ canManage: false });
    await screen.findByTestId('project-invite-7');
    expect(screen.getByTestId('project-invites-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('invite-people')).toBeNull();
    expect(screen.queryByTestId('invite-resend-7')).toBeNull();
    unmount();
    renderTab({ canManage: true, archived: true });
    await screen.findByTestId('project-invite-7');
    expect(screen.queryByTestId('invite-people')).toBeNull();
  });
});
