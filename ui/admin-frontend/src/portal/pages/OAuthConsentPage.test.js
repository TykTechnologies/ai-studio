import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, Routes, Route } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import axios from 'axios';
import theme from '../../admin/theme';
import OAuthConsentPage from './OAuthConsentPage';

jest.mock('axios');
jest.mock('./AuthLayout', () => ({ children }) => <div>{children}</div>);
jest.mock('../../admin/utils/urlUtils', () => ({ fetchCSRFToken: jest.fn() }));


const details = (redirect) => ({
  data: {
    auth_req_id: 'req-1',
    client_name: 'Cursor',
    scopes: ['mcp'],
    available_apps: [{ id: 1, name: 'My App', description: '', tools: ['search'] }],
    ...redirect,
  },
});

const renderPage = () =>
  render(
    <ThemeProvider theme={theme}>
      <MemoryRouter initialEntries={['/oauth/consent?auth_req_id=req-1']}>
        <Routes>
          <Route path="/oauth/consent" element={<OAuthConsentPage />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe('OAuthConsentPage redirect target', () => {
  let consoleError;
  beforeEach(() => {
    consoleError = jest.spyOn(console, 'error').mockImplementation(() => {});
  });
  afterEach(() => {
    consoleError.mockRestore();
    jest.resetAllMocks();
  });

  test('shows the host and full URI of an https redirect, without a warning', async () => {
    axios.get.mockResolvedValue(details({
      redirect_uri: 'https://client.example.com/oauth/callback',
      redirect_host: 'client.example.com',
      redirect_kind: 'https',
      redirect_warning: false,
    }));
    renderPage();

    expect(await screen.findByText('client.example.com')).toBeInTheDocument();
    expect(screen.getByText('Use the tools of the app you select, over MCP')).toBeInTheDocument();
    expect(screen.getByText('https://client.example.com/oauth/callback')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('names the host of a metadata document client', async () => {
    axios.get.mockResolvedValue(details({
      client_host: 'agent.example.com',
      redirect_uri: 'https://client.example.com/oauth/callback',
      redirect_host: 'client.example.com',
      redirect_kind: 'https',
    }));
    renderPage();
    expect(await screen.findByTestId('oauth-consent-client-host')).toHaveTextContent('described by agent.example.com');
  });

  test('no client host for a registered client', async () => {
    axios.get.mockResolvedValue(details({
      redirect_uri: 'https://client.example.com/oauth/callback',
      redirect_host: 'client.example.com',
      redirect_kind: 'https',
    }));
    renderPage();
    expect(await screen.findByText('client.example.com')).toBeInTheDocument();
    expect(screen.queryByTestId('oauth-consent-client-host')).not.toBeInTheDocument();
  });

  test('warns about a loopback redirect', async () => {
    axios.get.mockResolvedValue(details({
      redirect_uri: 'http://127.0.0.1:33418/callback',
      redirect_host: '127.0.0.1:33418',
      redirect_kind: 'loopback',
      redirect_warning: true,
    }));
    renderPage();

    expect(await screen.findByText('127.0.0.1:33418')).toBeInTheDocument();
    expect(screen.getByText('http://127.0.0.1:33418/callback')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent(/on your own computer/);
  });

  test('warns about a custom-scheme redirect', async () => {
    axios.get.mockResolvedValue(details({
      redirect_uri: 'cursor://anysphere.cursor-retrieval/oauth/callback',
      redirect_host: 'cursor://anysphere.cursor-retrieval',
      redirect_kind: 'custom_scheme',
      redirect_warning: true,
    }));
    renderPage();

    expect(await screen.findByText('cursor://anysphere.cursor-retrieval')).toBeInTheDocument();
    expect(screen.getByText('cursor://anysphere.cursor-retrieval/oauth/callback')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent(/custom app link/);
  });
});

describe('OAuthConsentPage coding agent sign-in', () => {
  let submit;
  beforeEach(() => {
    jest.spyOn(console, 'error').mockImplementation(() => {});
    submit = jest.spyOn(HTMLFormElement.prototype, 'submit').mockImplementation(() => {});
  });
  afterEach(() => {
    jest.restoreAllMocks();
    jest.resetAllMocks();
  });

  test('needs a project chosen and posts it', async () => {
    axios.get.mockResolvedValue(details({
      scopes: ['llm'],
      agent_type: 'codex',
      available_apps: [{ id: 1, name: 'My App', description: '', tools: [] }],
      projects: [{ id: 3, name: 'Alpha', budget_code: 'A1' }, { id: 4, name: 'Beta', budget_code: 'B1' }],
      project_required: true,
    }));
    renderPage();

    const picker = await screen.findByTestId('sign-in-project');
    expect(screen.getByText('Use LLMs through AI Studio')).toBeInTheDocument();
    expect(screen.queryByText('llm')).not.toBeInTheDocument();
    const allow = screen.getByRole('button', { name: 'Allow' });
    expect(allow).toBeDisabled();
    fireEvent.mouseDown(within(picker).getByRole('combobox'));
    fireEvent.click(await screen.findByRole('option', { name: 'Alpha (A1)' }));
    expect(allow).not.toBeDisabled();
    fireEvent.click(allow);

    await waitFor(() => expect(submit).toHaveBeenCalled());
    const fields = Object.fromEntries(new FormData(submit.mock.instances[0]));
    expect(fields.project_id).toBe('3');
    // znqr.171: the App is the user's App in the project, never sent.
    expect(fields).not.toHaveProperty('selected_app_id');
  });

  test('a project-bound sign-in shows no App chooser', async () => {
    axios.get.mockResolvedValue(details({
      scopes: ['llm'],
      agent_type: 'claude_code',
      available_apps: [{ id: 1, name: 'My App', description: '', tools: [] }, { id: 2, name: 'Other', description: '', tools: [] }],
      projects: [{ id: 3, name: 'Alpha', budget_code: 'A1' }],
      default_project_id: 3,
    }));
    renderPage();

    expect(await screen.findByTestId('oauth-consent-project-app')).toBeInTheDocument();
    expect(screen.queryByText('App Selection')).not.toBeInTheDocument();
    const allow = screen.getByRole('button', { name: 'Allow' });
    expect(allow).not.toBeDisabled();
    fireEvent.click(allow);
    await waitFor(() => expect(submit).toHaveBeenCalled());
    const fields = Object.fromEntries(new FormData(submit.mock.instances[0]));
    expect(fields.project_id).toBe('3');
    expect(fields).not.toHaveProperty('selected_app_id');
  });

  test('a sign-in without projects still chooses an App', async () => {
    axios.get.mockResolvedValue(details({
      scopes: ['llm'],
      agent_type: 'codex',
      available_apps: [{ id: 1, name: 'My App', description: '', tools: [] }],
    }));
    renderPage();

    expect(await screen.findByText('App Selection')).toBeInTheDocument();
    expect(screen.queryByTestId('oauth-consent-project-app')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
    await waitFor(() => expect(submit).toHaveBeenCalled());
    const fields = Object.fromEntries(new FormData(submit.mock.instances[0]));
    expect(fields.selected_app_id).toBe('1');
    expect(fields).not.toHaveProperty('project_id');
  });

  test('no project picker for an MCP client', async () => {
    axios.get.mockResolvedValue(details({}));
    renderPage();
    expect(await screen.findByText('Cursor')).toBeInTheDocument();
    expect(screen.queryByTestId('sign-in-project')).not.toBeInTheDocument();
  });
});
