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

const older = [
  { edge_id: 'edge-eu-1', namespace: 'eu', version: '2.2.0', status: 'connected' },
  { edge_id: 'edge-old', namespace: '', version: '', status: 'registered' },
];
const withoutPersonalKeys = [{ edge_id: 'edge-od', namespace: 'us', version: '2.4.0', status: 'connected' }];

describe('OlderEdgesBanner', () => {
  afterEach(() => jest.clearAllMocks());

  it('lists the older edges serving the project with their namespace and version', async () => {
    getProjectOlderEdges.mockResolvedValue({ older, withoutPersonalKeys: [] });
    renderBanner();
    const banner = await screen.findByTestId('older-edges-warning');
    expect(getProjectOlderEdges).toHaveBeenCalledWith('7');
    expect(banner).toHaveTextContent('2 edge gateways need an upgrade');
    expect(banner).toHaveTextContent("serve this project's Apps");
    const items = screen.getAllByTestId('older-edge');
    expect(items[0]).toHaveTextContent('edge-eu-1 (namespace eu, version 2.2.0)');
    expect(items[1]).toHaveTextContent('edge-old (namespace global, version unknown)');
    expect(screen.queryByTestId('no-personal-keys-warning')).not.toBeInTheDocument();
  });

  it('lists the edges without full credential sync in their own warning', async () => {
    getProjectOlderEdges.mockResolvedValue({ older: [], withoutPersonalKeys });
    renderBanner();
    const banner = await screen.findByTestId('no-personal-keys-warning');
    expect(banner).toHaveTextContent('1 edge gateway refuses personal keys');
    expect(banner).toHaveTextContent("serve this project's Apps");
    expect(banner).toHaveTextContent('EDGE_CREDENTIAL_SYNC=full');
    expect(screen.getByTestId('no-personal-keys-edge')).toHaveTextContent('edge-od (namespace us, version 2.4.0)');
    expect(screen.queryByTestId('older-edges-warning')).not.toBeInTheDocument();
  });

  it('shows both warnings when both lists have edges', async () => {
    getProjectOlderEdges.mockResolvedValue({ older, withoutPersonalKeys });
    renderBanner();
    expect(await screen.findByTestId('older-edges-warning')).toBeInTheDocument();
    expect(screen.getByTestId('no-personal-keys-warning')).toBeInTheDocument();
  });

  it('shows nothing when both lists are empty', async () => {
    getProjectOlderEdges.mockResolvedValue({ older: [], withoutPersonalKeys: [] });
    renderBanner();
    await waitFor(() => expect(getProjectOlderEdges).toHaveBeenCalled());
    expect(screen.queryByTestId('older-edges-warning')).not.toBeInTheDocument();
    expect(screen.queryByTestId('no-personal-keys-warning')).not.toBeInTheDocument();
  });

  it('shows nothing to a caller who may not read the lists', async () => {
    getProjectOlderEdges.mockRejectedValue(Object.assign(new Error('Forbidden'), { status: 403 }));
    renderBanner();
    await waitFor(() => expect(getProjectOlderEdges).toHaveBeenCalled());
    expect(screen.queryByTestId('older-edges-warning')).not.toBeInTheDocument();
    expect(screen.queryByTestId('no-personal-keys-warning')).not.toBeInTheDocument();
  });
});
