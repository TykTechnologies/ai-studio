import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import UserProjectsSection from './UserProjectsSection';
import { getUserProjects } from '../../services/projectGovernanceService';
import { PermissionDeniedError } from '../../utils/apiErrors';
import { userProjects } from '../projects/governance/fixtures';

jest.mock('../../services/projectGovernanceService', () => ({ getUserProjects: jest.fn() }));

const renderIt = () =>
  render(
    <MemoryRouter>
      <UserProjectsSection userId="8" />
    </MemoryRouter>
  );

describe('UserProjectsSection', () => {
  beforeEach(() => jest.clearAllMocks());

  it("shows the user's spend in each project and outside projects", async () => {
    getUserProjects.mockResolvedValue(userProjects);
    renderIt();
    const row = await screen.findByTestId('user-project-3');
    expect(row).toHaveTextContent('Apollo');
    expect(row).toHaveTextContent('APL-100');
    expect(row).toHaveTextContent('$25.50');
    expect(row).toHaveTextContent('2,500');
    expect(screen.getByTestId('user-projects-outside')).toHaveTextContent('$4.50');
    expect(getUserProjects).toHaveBeenCalledWith('8', expect.objectContaining({ end_date: expect.any(String) }));
  });

  it('leaves out the outside row for callers who do not read every project', async () => {
    getUserProjects.mockResolvedValue({ ...userProjects, projects: [], outside_spent: null, outside: null });
    renderIt();
    expect(await screen.findByTestId('user-projects-empty')).toBeInTheDocument();
    expect(screen.queryByTestId('user-projects-outside')).toBeNull();
  });

  it('warns when the spend mixes currencies', async () => {
    getUserProjects.mockResolvedValue({ ...userProjects, outside_spent: { EUR: 1, USD: 2 } });
    renderIt();
    expect(await screen.findByTestId('mixed-currency')).toBeInTheDocument();
    expect(screen.getByTestId('user-projects-outside')).toHaveTextContent('EUR 1.00, USD 2.00');
  });

  it('is hidden from callers without access to Projects', async () => {
    getUserProjects.mockRejectedValue(new PermissionDeniedError('denied'));
    const { container } = renderIt();
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });
});
