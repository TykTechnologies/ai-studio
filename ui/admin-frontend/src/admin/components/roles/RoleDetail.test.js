import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import RoleDetail from './RoleDetail';
import { getRole, listBindings } from '../../services/rbacService';
import { usePermissions } from '../../context/PermissionsContext';

jest.mock('../../services/rbacService', () => ({
  ...jest.requireActual('../../services/rbacService'),
  getRole: jest.fn(),
  listBindings: jest.fn(),
  cloneRole: jest.fn(),
}));
jest.mock('../../context/PermissionsContext', () => ({ usePermissions: jest.fn() }));
jest.mock('../../hooks/usePermissionCatalogue', () => () => ({ loading: false, grouped: [], byKey: new Map(), actions: [] }));
jest.mock('../../../components/common/Icon', () => ({
  __esModule: true,
  default: ({ name }) => <span data-testid={`icon-${name}`} />,
}));

const renderPage = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter initialEntries={['/admin/roles/8']}>
        <Routes>
          <Route path="/admin/roles/:id" element={<RoleDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe('RoleDetail', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    usePermissions.mockReturnValue({ can: () => true, canAny: () => true, canAll: () => true });
    listBindings.mockResolvedValue([]);
  });

  it('shows a project role read-only with its exact project actions', async () => {
    getRole.mockResolvedValue({
      id: '8',
      attributes: {
        name: 'Project Coordinator',
        slug: 'project-coordinator',
        is_system: true,
        project_role: true,
        permissions: [],
        project_actions: [
          { key: 'project:read', label: 'View the project' },
          { key: 'project:invites', label: 'Invite people to the project' },
        ],
      },
    });
    renderPage();
    const actions = await screen.findByTestId('project-role-actions');
    expect(actions).toHaveTextContent('View the project');
    expect(actions).toHaveTextContent('Invite people to the project');
    expect(screen.getByTestId('project-role-note')).toHaveTextContent('cannot be edited, cloned or bound');
    expect(screen.queryByText('Clone role')).toBeNull();
    expect(screen.queryByText('Edit role')).toBeNull();
    expect(screen.queryByText('Assigned to')).toBeNull();
  });

  it('still offers Clone on other system roles', async () => {
    getRole.mockResolvedValue({
      id: '3',
      attributes: { name: 'Viewer', slug: 'viewer', is_system: true, permissions: ['*'] },
    });
    renderPage();
    expect(await screen.findByText('Clone role')).toBeInTheDocument();
    expect(screen.queryByTestId('project-role-actions')).toBeNull();
  });
});
