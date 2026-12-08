import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import ProjectsAccessGate from './ProjectsAccessGate';
import { usePermissions } from '../../context/PermissionsContext';
import { getMyProjectRoles } from '../../services/projectsService';

jest.mock('../../context/PermissionsContext', () => ({ usePermissions: jest.fn() }));
jest.mock('../../services/projectsService', () => ({ getMyProjectRoles: jest.fn() }));
jest.mock('../rbac/PermissionDeniedPanel', () => ({
  __esModule: true,
  default: ({ required }) => <div data-testid="denied">{required.join(',')}</div>,
}));

const allow = (perms) => {
  const can = (p) => perms.includes(p);
  usePermissions.mockReturnValue({ can, canAnywhere: can });
};

const renderGate = () =>
  render(
    <MemoryRouter>
      <ProjectsAccessGate>
        <div data-testid="page" />
      </ProjectsAccessGate>
    </MemoryRouter>
  );

describe('ProjectsAccessGate', () => {
  beforeEach(() => jest.clearAllMocks());

  it('opens for projects read without asking for project roles', () => {
    allow(['projects:read']);
    renderGate();
    expect(screen.getByTestId('page')).toBeInTheDocument();
    expect(getMyProjectRoles).not.toHaveBeenCalled();
  });

  it('opens for a Project Coordinator with no permission', async () => {
    allow([]);
    getMyProjectRoles.mockResolvedValue([{ project_id: 7, role: 'coordinator' }]);
    renderGate();
    expect(await screen.findByTestId('page')).toBeInTheDocument();
  });

  it('denies without projects read and without a project role', async () => {
    allow(['users:read']);
    getMyProjectRoles.mockResolvedValue([]);
    renderGate();
    expect(await screen.findByTestId('denied')).toHaveTextContent('projects:read');
    expect(screen.queryByTestId('page')).toBeNull();
  });
});
