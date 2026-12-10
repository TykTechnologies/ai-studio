import React from 'react';
import { render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import WorkspaceEffectivePermissions from './WorkspaceEffectivePermissions';
import usePermissionCatalogue from '../../hooks/usePermissionCatalogue';

jest.mock('../../hooks/usePermissionCatalogue');

const catalogue = {
  loading: false,
  actions: ['read', 'write'],
  byKey: new Map([
    ['llms', { key: 'llms', label: 'Model providers' }],
    ['apps', { key: 'apps', label: 'Apps' }],
  ]),
  grouped: [
    {
      group: 'Model management',
      resources: [
        { key: 'llms', label: 'Model providers', actions: ['read', 'write'] },
        { key: 'apps', label: 'Apps', actions: ['read', 'write'] },
      ],
    },
  ],
};

describe('WorkspaceEffectivePermissions', () => {
  beforeEach(() => usePermissionCatalogue.mockReturnValue(catalogue));

  it('renders the global section and one section per Workspace with its roles', () => {
    render(
      <ThemeProvider theme={adminTheme}>
        <WorkspaceEffectivePermissions
          access={{
            permissions: ['apps:read'],
            sources: { 'apps:read': [{ role_id: 2, role_name: 'Viewer', via: 'direct' }] },
            workspaces: [
              {
                id: 4,
                name: 'Ops',
                permissions: ['llms:read', 'llms:write'],
                sources: {
                  'llms:read': [{ role_id: 3, role_name: 'Editor', via: 'group', group_id: 9, group_name: 'Platform' }],
                  'llms:write': [{ role_id: 3, role_name: 'Editor', via: 'group', group_id: 9, group_name: 'Platform' }],
                },
              },
              { id: 6, name: 'Data', permissions: ['apps:write'], roles: [{ id: 7, name: 'App Ops' }] },
            ],
          }}
        />
      </ThemeProvider>
    );
    expect(screen.getByText('Global (every Workspace)')).toBeInTheDocument();
    const ops = screen.getByTestId('effective-workspace-4');
    expect(within(ops).getByText('Workspace: Ops')).toBeInTheDocument();
    expect(within(ops).getByText('Editor via team Platform')).toBeInTheDocument();
    expect(within(ops).getByText(/Model providers/)).toBeInTheDocument();
    const data = screen.getByTestId('effective-workspace-6');
    expect(within(data).getByText('App Ops')).toBeInTheDocument();
  });

  it('has no Workspace sections without scoped roles', () => {
    render(
      <ThemeProvider theme={adminTheme}>
        <WorkspaceEffectivePermissions access={{ permissions: ['*'], workspaces: [] }} />
      </ThemeProvider>
    );
    expect(screen.getByText('Global (every Workspace)')).toBeInTheDocument();
    expect(screen.queryByText(/^Workspace:/)).toBeNull();
  });

  it('lists the project roles, each linking to its project', () => {
    render(
      <ThemeProvider theme={adminTheme}>
        <MemoryRouter>
          <WorkspaceEffectivePermissions
            access={{
              permissions: [],
              workspaces: [],
              project_roles: [
                { project_id: 5, project_name: 'Apollo', role: 'lead', role_name: 'Project Lead', label: 'Project Lead of Apollo' },
                { project_id: 6, project_name: 'Hermes', role: 'coordinator', role_name: 'Project Coordinator', label: 'Project Coordinator of Hermes' },
              ],
            }}
          />
        </MemoryRouter>
      </ThemeProvider>
    );
    const section = screen.getByTestId('effective-project-roles');
    expect(within(section).getByText('Project Lead of Apollo')).toBeInTheDocument();
    expect(screen.getByTestId('effective-project-role-6')).toHaveAttribute('href', '/admin/projects/6');
  });

  it('has no project roles section without any', () => {
    render(
      <ThemeProvider theme={adminTheme}>
        <WorkspaceEffectivePermissions access={{ permissions: [], workspaces: [], project_roles: [] }} />
      </ThemeProvider>
    );
    expect(screen.queryByTestId('effective-project-roles')).toBeNull();
  });
});
