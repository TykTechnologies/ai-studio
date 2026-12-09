import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import OlderEdgesBanner from './OlderEdgesBanner';
import { getProjectOlderEdges } from '../../services/projectsService';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  getProjectOlderEdges: jest.fn(),
}));

const renderBanner = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <OlderEdgesBanner projectId="7" />
    </ThemeProvider>
  );

describe('OlderEdgesBanner', () => {
  afterEach(() => jest.clearAllMocks());

  it('lists the older edges serving the project with their namespace and version', async () => {
    getProjectOlderEdges.mockResolvedValue([
      { edge_id: 'edge-eu-1', namespace: 'eu', version: '2.2.0', status: 'connected' },
      { edge_id: 'edge-old', namespace: '', version: '', status: 'registered' },
    ]);
    renderBanner();
    const banner = await screen.findByTestId('project-older-edges');
    expect(getProjectOlderEdges).toHaveBeenCalledWith('7');
    expect(banner).toHaveTextContent('2 edge gateways need an upgrade');
    const items = screen.getAllByTestId('project-older-edge');
    expect(items[0]).toHaveTextContent('edge-eu-1 (namespace eu, version 2.2.0)');
    expect(items[1]).toHaveTextContent('edge-old (namespace global, version unknown)');
  });

  it('shows nothing when every edge reports projects_v1', async () => {
    getProjectOlderEdges.mockResolvedValue([]);
    renderBanner();
    await waitFor(() => expect(getProjectOlderEdges).toHaveBeenCalled());
    expect(screen.queryByTestId('project-older-edges')).not.toBeInTheDocument();
  });

  it('shows nothing to a caller who may not read the list', async () => {
    getProjectOlderEdges.mockRejectedValue(Object.assign(new Error('Forbidden'), { status: 403 }));
    renderBanner();
    await waitFor(() => expect(getProjectOlderEdges).toHaveBeenCalled());
    expect(screen.queryByTestId('project-older-edges')).not.toBeInTheDocument();
  });
});
