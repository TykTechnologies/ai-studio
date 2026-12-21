import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, Routes, Route } from 'react-router-dom';
import { ThemeProvider } from '@mui/material/styles';
import theme from '../../admin/theme';
import pubClient from '../../admin/utils/pubClient';
import OAuthDevicePage from './OAuthDevicePage';

jest.mock('../../admin/utils/pubClient', () => ({ get: jest.fn(), post: jest.fn() }));
jest.mock('./AuthLayout', () => ({ children }) => <div>{children}</div>);

const details = (apps) => ({
  data: { client_id: 'c1', client_name: 'Coding CLI', scope: 'mcp', apps },
});

const renderPage = (entry = '/oauth/device') =>
  render(
    <ThemeProvider theme={theme}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route path="/oauth/device" element={<OAuthDevicePage />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe('OAuthDevicePage', () => {
  afterEach(() => jest.resetAllMocks());

  test('looks up an entered code and approves it for the only App', async () => {
    pubClient.get.mockResolvedValue(details([{ id: 7, name: 'My App' }]));
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage();

    fireEvent.change(screen.getByPlaceholderText('XXXX-XXXX'), { target: { value: 'bcdf-ghjk' } });
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));

    expect(await screen.findByText('Coding CLI')).toBeInTheDocument();
    expect(pubClient.get).toHaveBeenCalledWith('/auth/device_details', { params: { user_code: 'BCDF-GHJK' } });
    expect(screen.getByTestId('device-code')).toHaveTextContent('BCDF-GHJK');

    fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
    expect(await screen.findByText('Device connected')).toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith('/auth/device_decision', { user_code: 'BCDF-GHJK', decision: 'approve', app_id: 7 });
  });

  test('shows the client ID, the scopes, how the client was registered and the phishing warning', async () => {
    pubClient.get.mockResolvedValue({
      data: { client_id: 'c-123', client_name: 'Claude Code', scope: 'mcp llm', self_registered: false, apps: [{ id: 7, name: 'My App' }] },
    });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByText('Claude Code')).toBeInTheDocument();
    expect(screen.getByTestId('device-client-id')).toHaveTextContent('c-123');
    expect(screen.getByTestId('device-scopes')).toHaveTextContent('mcp, llm');
    expect(screen.getByTestId('device-registration')).toHaveTextContent('Provisioned by your administrator');
    expect(screen.getByTestId('device-phishing-warning')).toHaveTextContent(/started this sign-in yourself/);
    expect(screen.getByTestId('device-phishing-warning')).toHaveTextContent(/If someone sent you this link or code, deny/);
  });

  test('says when the client registered itself', async () => {
    pubClient.get.mockResolvedValue({
      data: { client_id: 'c-9', client_name: 'Claude Code', scope: '', self_registered: true, apps: [] },
    });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByTestId('device-registration')).toHaveTextContent(/Registered by the application itself/);
    expect(screen.getByTestId('device-scopes')).toHaveTextContent('the tools of the App you select');
    expect(screen.getByTestId('device-phishing-warning')).toBeInTheDocument();
  });

  test('takes the code from verification_uri_complete and denies', async () => {
    pubClient.get.mockResolvedValue(details([{ id: 1, name: 'A' }, { id: 2, name: 'B' }]));
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByText('Coding CLI')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Allow' })).toBeDisabled();

    fireEvent.click(screen.getByRole('button', { name: 'Deny' }));
    expect(await screen.findByText('Request denied')).toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith('/auth/device_decision', { user_code: 'BCDF-GHJK', decision: 'deny', app_id: 0 });
  });

  test('says so when the user has no App to give', async () => {
    pubClient.get.mockResolvedValue(details([]));
    renderPage('/oauth/device?user_code=BCDF-GHJK');
    expect(await screen.findByText(/no active App/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Allow' })).toBeDisabled();
  });

  test('shows the server error for an unknown code and stays on the entry form', async () => {
    pubClient.get.mockRejectedValue({ response: { status: 404, data: { errors: [{ detail: 'Unknown or expired code' }] } } });
    renderPage('/oauth/device?user_code=ZZZZ-ZZZZ');
    const alert = await screen.findByRole('alert');
    expect(within(alert).getByText('Unknown or expired code')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Continue' })).toBeEnabled());
  });

  test('a coding agent sign-in with several projects needs one chosen', async () => {
    pubClient.get.mockResolvedValue({
      data: {
        client_id: 'claude-code', client_name: 'Claude Code', scope: 'llm', agent_type: 'claude_code',
        apps: [{ id: 7, name: 'My App' }],
        projects: [{ id: 3, name: 'Alpha', budget_code: 'A1' }, { id: 4, name: 'Beta', budget_code: 'B1' }],
        project_required: true,
      },
    });
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByText(/use the LLMs of one of your Apps/)).toBeInTheDocument();
    expect(screen.getByTestId('sign-in-project')).toHaveTextContent('Choose the project');
    expect(screen.getByRole('button', { name: 'Allow' })).toBeDisabled();

    fireEvent.mouseDown(within(screen.getByTestId('sign-in-project')).getByRole('combobox'));
    fireEvent.click(await screen.findByRole('option', { name: 'Beta (B1)' }));
    fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
    expect(await screen.findByText('Device connected')).toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith('/auth/device_decision', { user_code: 'BCDF-GHJK', decision: 'approve', project_id: 4 });
  });

  test('a coding agent sign-in binds the default project unless changed', async () => {
    pubClient.get.mockResolvedValue({
      data: {
        client_id: 'codex', client_name: 'Codex', scope: 'llm', agent_type: 'codex',
        apps: [{ id: 7, name: 'My App' }],
        projects: [{ id: 3, name: 'Alpha', budget_code: 'A1' }],
        default_project_id: 3,
      },
    });
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByTestId('sign-in-project')).toHaveTextContent('Alpha (A1)');
    fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
    await waitFor(() =>
      expect(pubClient.post).toHaveBeenCalledWith('/auth/device_decision', { user_code: 'BCDF-GHJK', decision: 'approve', project_id: 3 }),
    );
  });

  // znqr.171: a project-bound sign-in uses the user's App in the project,
  // so the App chooser is hidden and no App is sent.
  test('a project-bound sign-in shows no App chooser and sends no App', async () => {
    pubClient.get.mockResolvedValue({
      data: {
        client_id: 'claude-code', client_name: 'Claude Code', scope: 'llm', agent_type: 'claude_code',
        apps: [{ id: 7, name: 'My App' }, { id: 8, name: 'Other App' }],
        projects: [{ id: 3, name: 'Alpha', budget_code: 'A1' }],
        default_project_id: 3,
      },
    });
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByTestId('device-project-app')).toHaveTextContent('your App in the project');
    expect(screen.queryByText('Select an app...')).not.toBeInTheDocument();
    const allow = screen.getByRole('button', { name: 'Allow' });
    expect(allow).not.toBeDisabled();
    fireEvent.click(allow);
    await waitFor(() => expect(pubClient.post).toHaveBeenCalled());
    const body = pubClient.post.mock.calls[0][1];
    expect(body).not.toHaveProperty('app_id');
    expect(body).toEqual({ user_code: 'BCDF-GHJK', decision: 'approve', project_id: 3 });
  });

  test('a sign-in without projects still chooses an App', async () => {
    pubClient.get.mockResolvedValue({
      data: {
        client_id: 'codex', client_name: 'Codex', scope: 'llm', agent_type: 'codex',
        apps: [{ id: 7, name: 'My App' }],
      },
    });
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage('/oauth/device?user_code=BCDF-GHJK');

    expect(await screen.findByText(/use the LLMs of one of your Apps/)).toBeInTheDocument();
    expect(screen.queryByTestId('device-project-app')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
    await waitFor(() =>
      expect(pubClient.post).toHaveBeenCalledWith('/auth/device_decision', { user_code: 'BCDF-GHJK', decision: 'approve', app_id: 7 }),
    );
  });

  test('no project picker for other clients', async () => {
    pubClient.get.mockResolvedValue(details([{ id: 7, name: 'My App' }]));
    renderPage('/oauth/device?user_code=BCDF-GHJK');
    expect(await screen.findByText('Coding CLI')).toBeInTheDocument();
    expect(screen.queryByTestId('sign-in-project')).not.toBeInTheDocument();
  });
});
