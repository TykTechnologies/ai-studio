import React from 'react';
import { screen, waitFor, fireEvent } from '@testing-library/react';
import { MemoryRouter, Routes, Route } from 'react-router-dom';
import { renderWithTheme } from '../../../test-utils/render-with-theme';
import { pickIssuer, tokenAuthPuts, tokenAuthResponse, tokenSwitch } from '../../../test-utils/tokenAuth';
import PluginForm from './PluginForm';
import pluginService from '../../services/pluginService';
import apiClient from '../../utils/apiClient';
import { PermissionsProvider } from '../../context/PermissionsContext';
import { clearIdentity } from '../../utils/identityStore';

// TAS-51 task 11: Token authentication on a plugin's custom endpoints.
// Edit only: the form offers no custom_endpoint hook on Create (a plugin's
// custom endpoints come from its manifest once it is loaded), so the
// section first appears when editing a plugin that has them.

jest.mock('../../utils/apiClient', () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn() },
}));
jest.mock('../../services/pluginService', () => {
  const actual = jest.requireActual('../../services/pluginService');
  return {
    __esModule: true,
    ...actual,
    default: {
      getAvailableHookTypes: () => actual.default.getAvailableHookTypes(),
      getPlugin: jest.fn(),
      updatePlugin: jest.fn(),
      createPlugin: jest.fn(),
    },
  };
});
let mockEnterprise = true;
jest.mock('../../context/EditionContext', () => ({ useIsEnterprise: () => mockEnterprise }));
jest.mock('../../hooks/usePluginPolicy', () => ({ __esModule: true, default: () => ({ policy: null }) }));
jest.mock('../../../components/unsaved-changes', () => ({
  useUnsavedForm: () => ({ markSaved: jest.fn() }),
  useConfirmNavigation: () => (fn) => fn(),
}));
jest.mock('../common/EdgeAvailabilitySection', () => () => null);
jest.mock('../rbac/PublishSwitch', () => () => null);
jest.mock('./PluginConfigurationSection', () => () => null);
jest.mock('../common/AllowInternalHostSwitch', () => () => null);

const mockNavigate = jest.fn();
jest.mock('react-router-dom', () => ({
  ...jest.requireActual('react-router-dom'),
  useNavigate: () => mockNavigate,
}));

const plugin = (hookType) => ({
  id: '7',
  name: 'Webhooks',
  description: '',
  command: 'file:///plugins/webhooks',
  config: {},
  hookType,
  isActive: true,
  namespace: 'global',
  ociReference: '',
  allowInternalHost: false,
});

const identity = (permissions) => ({ id: '9', attributes: { has_admin_access: true, rbac_enabled: true, permissions } });

let stored;

const renderForm = (permissions = ['plugins:read', 'plugins:write']) =>
  renderWithTheme(
    <MemoryRouter initialEntries={['/admin/plugins/edit/7']}>
      <PermissionsProvider identity={identity(permissions)}>
        <Routes>
          <Route path="/admin/plugins/edit/:id" element={<PluginForm mode="edit" />} />
        </Routes>
      </PermissionsProvider>
    </MemoryRouter>,
  );

describe('PluginForm token authentication', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    mockEnterprise = true;
    stored = { enabled: false, issuer_ids: [], allow_app_keys: false };
    pluginService.getPlugin.mockResolvedValue(plugin('custom_endpoint'));
    pluginService.updatePlugin.mockResolvedValue(plugin('custom_endpoint'));
    apiClient.get.mockImplementation((url) => tokenAuthResponse(url, stored) || Promise.resolve({ data: { data: [] } }));
    apiClient.put.mockResolvedValue({ data: {} });
  });

  it('turns on token auth for a plugin with custom endpoints and saves it', async () => {
    renderForm();
    await screen.findByDisplayValue('file:///plugins/webhooks');
    await waitFor(() => expect(tokenSwitch()).toBeEnabled());
    fireEvent.click(tokenSwitch());
    await pickIssuer('Okta');
    fireEvent.click(screen.getByRole('button', { name: 'Update plugin' }));

    await waitFor(() => expect(tokenAuthPuts('/plugins/7/token-auth')).toHaveLength(1));
    expect(tokenAuthPuts('/plugins/7/token-auth')[0]).toEqual({ enabled: true, issuer_ids: [2], allow_app_keys: false });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(mockNavigate.mock.calls[0][1].state.snackbar.severity).toBe('success');
  });

  it('is read-only without plugins write', async () => {
    stored = { enabled: true, issuer_ids: [], allow_app_keys: false };
    renderForm(['plugins:read']);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
  });

  it('has no section for a plugin without custom endpoints', async () => {
    pluginService.getPlugin.mockResolvedValue(plugin('post_auth'));
    renderForm();
    await screen.findByDisplayValue('file:///plugins/webhooks');
    expect(screen.queryByTestId('token-auth-section')).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith('/plugins/7/token-auth');
  });

  it('is hidden in the Community Edition', async () => {
    mockEnterprise = false;
    renderForm();
    await screen.findByDisplayValue('file:///plugins/webhooks');
    expect(screen.queryByTestId('token-auth-section')).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith('/plugins/7/token-auth');
  });
});
