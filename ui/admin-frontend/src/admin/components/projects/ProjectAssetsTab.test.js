import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectAssetsTab from './ProjectAssetsTab';
import pubClient from '../../utils/pubClient';
import apiClient, { appToolAPI } from '../../utils/apiClient';
import { listAll } from '../../utils/listAll';
import {
  getProjectAssets,
  getProjectPendingPush,
  previewProjectAssets,
  setProjectAssets,
} from '../../services/projectsService';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  getProjectAssets: jest.fn(),
  getProjectPendingPush: jest.fn(),
  previewProjectAssets: jest.fn(),
  setProjectAssets: jest.fn(),
}));
jest.mock('../../utils/pubClient', () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock('../../utils/apiClient', () => ({
  __esModule: true,
  default: { get: jest.fn() },
  appToolAPI: { listAvailableTools: jest.fn() },
}));
jest.mock('../../utils/listAll', () => ({ listAll: jest.fn() }));

const jsonApi = (id, name, privacy) => ({ id: String(id), attributes: { name, privacy_score: privacy } });

const renderTab = (props) =>
  render(
    <ThemeProvider theme={adminTheme}>
      <MemoryRouter>
        <ProjectAssetsTab projectId="5" {...props} />
      </MemoryRouter>
    </ThemeProvider>
  );

// Opens an item type's Autocomplete and lists the option labels it offers.
// MUI resets an unfocused Autocomplete's input, so focus it first.
const offered = async (item) => {
  const name = `Add ${item}`;
  await waitFor(() => expect(screen.getByRole('combobox', { name })).not.toBeDisabled());
  const input = screen.getByRole('combobox', { name });
  fireEvent.focus(input);
  fireEvent.mouseDown(input);
  const options = await screen.findAllByRole('option');
  return options.map((o) => o.textContent);
};

describe('ProjectAssetsTab', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    listAll.mockImplementation((client, path) => client.get(path));
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: [] } });
    getProjectAssets.mockResolvedValue([{ type: 'llm', id: '1', name: 'GPT' }]);
    getProjectPendingPush.mockResolvedValue({ apps: [], namespaces: [] });
    pubClient.get.mockImplementation(async (path) => {
      switch (path) {
        case '/common/accessible-llms':
          return { data: [jsonApi(1, 'GPT', 50), jsonApi(2, 'Claude', 75)] };
        case '/common/accessible-datasources':
          return { data: [jsonApi(4, 'Wiki', 25)] };
        default:
          return { data: [] };
      }
    });
    apiClient.get.mockImplementation(async (path) => {
      if (path === '/llms') return { data: { data: [jsonApi(1, 'GPT', 50), jsonApi(2, 'Claude', 75), jsonApi(3, 'Secret LLM', 100)] } };
      return { data: { data: [] } };
    });
  });

  it('is read-only for a Project Coordinator', async () => {
    renderTab({ canEdit: false });
    expect(await screen.findByTestId('project-assets-view-llm')).toHaveTextContent('GPT');
    expect(screen.getByTestId('project-assets-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('edit-project-assets')).toBeNull();
  });

  it('names the assets member Apps do not get', async () => {
    getProjectAssets.mockResolvedValue([
      { type: 'tool', id: '1', name: 'Generative UI', left_out: 'chat_only' },
      { type: 'tool', id: '2', name: 'Search' },
    ]);
    renderTab({ canEdit: false });
    const note = await screen.findByTestId('project-assets-left-out');
    expect(note).toHaveTextContent('Member Apps do not get Generative UI (chat only');
    expect(note).not.toHaveTextContent('Search');
  });

  it("offers a Project Lead only their own entitlements", async () => {
    renderTab({ canEdit: true, entitledOnly: true });
    fireEvent.click(await screen.findByTestId('edit-project-assets'));
    expect(await screen.findByTestId('project-asset-entitled-note')).toBeInTheDocument();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith('/common/accessible-llms'));
    expect(apiClient.get).not.toHaveBeenCalledWith('/llms');
    const labels = await offered('model provider');
    expect(labels.join(' ')).toContain('Claude');
    expect(labels.join(' ')).not.toContain('Secret LLM');
  });

  it('offers an administrator every asset', async () => {
    renderTab({ canEdit: true });
    fireEvent.click(await screen.findByTestId('edit-project-assets'));
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith('/llms'));
    // The MCP server list allows at most 200 a page.
    expect(apiClient.get).toHaveBeenCalledWith('/mcp-servers', { params: { page_size: 200 } });
    const labels = await offered('model provider');
    expect(labels.join(' ')).toContain('Secret LLM');
  });

  it('shows the privacy refusal from the preview and applies after the impact dialog', async () => {
    previewProjectAssets.mockRejectedValueOnce(new Error('Data source Wiki has a higher privacy level than model provider GPT'));
    renderTab({ canEdit: true });
    fireEvent.click(await screen.findByTestId('edit-project-assets'));
    fireEvent.click(screen.getByTestId('preview-project-assets'));
    expect(await screen.findByTestId('project-asset-error')).toHaveTextContent('higher privacy level');
    expect(screen.queryByTestId('asset-impact-dialog')).toBeNull();

    previewProjectAssets.mockResolvedValueOnce({ member_apps: 12, edge_apps: 0, added: [], removed: [] });
    setProjectAssets.mockResolvedValueOnce([{ type: 'llm', id: '1', name: 'GPT' }]);
    fireEvent.click(screen.getByTestId('preview-project-assets'));
    expect(await screen.findByTestId('asset-impact-summary')).toHaveTextContent('12 member Apps');
    fireEvent.click(screen.getByTestId('asset-impact-confirm'));
    await waitFor(() => expect(setProjectAssets).toHaveBeenCalledWith('5', [{ type: 'llm', id: '1', name: 'GPT' }]));
    expect(await screen.findByText('Assets updated on every member App.')).toBeInTheDocument();
  });

  it('links the pending push when the project has Apps waiting for one', async () => {
    getProjectPendingPush.mockResolvedValue({ apps: [{ app_id: 1 }, { app_id: 2 }], namespaces: ['eu'] });
    renderTab({ canEdit: false });
    expect(await screen.findByTestId('project-pending-push')).toHaveTextContent('2 of this project');
    expect(screen.getByTestId('project-pending-push-link')).toHaveAttribute('href', '/admin/edge-gateways');
  });
});
