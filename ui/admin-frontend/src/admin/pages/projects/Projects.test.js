import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import Projects from './Projects';
import { listProjects } from '../../services/projectsService';
import { usePermissions } from '../../context/PermissionsContext';
import { EnterpriseFeatureError, PermissionDeniedError } from '../../utils/apiErrors';

const mockNavigate = jest.fn();
jest.mock('react-router-dom', () => ({ ...jest.requireActual('react-router-dom'), useNavigate: () => mockNavigate }));
jest.mock('../../services/projectsService', () => ({ listProjects: jest.fn() }));
jest.mock('../../components/projects/governance/OrgOverview', () => ({
  __esModule: true,
  default: () => <div data-testid="org-overview" />,
}));
jest.mock('../../services/workspacesService', () => ({ listWorkspaces: jest.fn(async () => []) }));
jest.mock('../../context/PermissionsContext', () => ({ usePermissions: jest.fn() }));
jest.mock('../../../components/common/Icon', () => ({
  __esModule: true,
  default: ({ name }) => <span data-testid={`icon-${name}`} />,
}));

const renderPage = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter>
        <Projects />
      </MemoryRouter>
    </ThemeProvider>
  );

const allow = (perms) => {
  const can = (p) => perms.includes(p);
  usePermissions.mockReturnValue({ can, canAnywhere: can, rbacEnabled: false });
};

describe('Projects page', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    allow(['projects:read', 'projects:write']);
  });

  it('shows the Enterprise upgrade prompt in Community Edition (402)', async () => {
    listProjects.mockRejectedValue(new EnterpriseFeatureError('Enterprise feature'));
    renderPage();
    expect(await screen.findByText(/Charge AI spend to billable budget codes/)).toBeInTheDocument();
    expect(screen.queryByTestId('add-project')).toBeNull();
  });

  it('lists projects with their budget code and status and opens one', async () => {
    listProjects.mockResolvedValue({
      data: [
        { id: '3', attributes: { name: 'Apollo', budget_code: 'APL-1', status: 'active' } },
        { id: '4', attributes: { name: 'Gemini', budget_code: 'GEM-2', status: 'archived' } },
      ],
      meta: { total_count: 2 },
    });
    renderPage();
    expect(await screen.findByText('APL-1')).toBeInTheDocument();
    expect(screen.getByTestId('project-status-archived')).toBeInTheDocument();
    expect(listProjects).toHaveBeenCalledWith(expect.objectContaining({ status: 'active' }));
    fireEvent.click(screen.getByTestId('project-row-3'));
    expect(mockNavigate).toHaveBeenCalledWith('/admin/projects/3');
  });

  it('offers Add project only with projects write', async () => {
    listProjects.mockResolvedValue({ data: [], meta: { total_count: 0 } });
    renderPage();
    expect(await screen.findByTestId('add-project')).toBeInTheDocument();

    allow(['projects:read']);
    renderPage();
    expect(screen.getAllByTestId('add-project')).toHaveLength(1);
  });

  it('says so when the role has no access', async () => {
    listProjects.mockRejectedValue(new PermissionDeniedError('denied'));
    renderPage();
    expect(await screen.findByText('Your role does not include access to Projects')).toBeInTheDocument();
  });
});
