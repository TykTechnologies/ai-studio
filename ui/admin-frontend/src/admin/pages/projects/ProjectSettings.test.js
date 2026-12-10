import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectSettings from './ProjectSettings';
import { getOlderProjectEdges, getProjectSettings, updateProjectSettings } from '../../services/projectSettingsService';
import { usePermissions } from '../../context/PermissionsContext';
import { EnterpriseFeatureError } from '../../utils/apiErrors';

jest.mock('../../services/projectSettingsService', () => ({
  getProjectSettings: jest.fn(),
  updateProjectSettings: jest.fn(),
  getOlderProjectEdges: jest.fn(),
}));
jest.mock('../../context/PermissionsContext', () => ({ usePermissions: jest.fn() }));

const renderPage = () =>
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectSettings />
    </ThemeProvider>
  );

describe('ProjectSettings', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    usePermissions.mockReturnValue({ can: () => true });
    getProjectSettings.mockResolvedValue({ personal_keys_enabled: false, require_project: false });
    getOlderProjectEdges.mockResolvedValue({ older: [], withoutPersonalKeys: [] });
  });

  it('turns personal keys on', async () => {
    updateProjectSettings.mockResolvedValue({ personal_keys_enabled: true, require_project: false });
    renderPage();
    const toggle = await screen.findByTestId('setting-personal-keys');
    expect(screen.getByTestId('project-settings-save')).toBeDisabled();
    fireEvent.click(toggle);
    fireEvent.click(screen.getByTestId('project-settings-save'));
    await waitFor(() =>
      expect(updateProjectSettings).toHaveBeenCalledWith({ personal_keys_enabled: true, require_project: false })
    );
    expect(await screen.findByTestId('project-settings-saved')).toHaveTextContent('next configuration push');
    expect(screen.getByTestId('setting-personal-keys')).toBeChecked();
  });

  it('lists the edges that refuse personal keys; none on an empty list', async () => {
    getOlderProjectEdges.mockResolvedValue({
      older: [{ edge_id: 'edge-old', namespace: 'eu', version: '2.1.0' }],
      withoutPersonalKeys: [{ edge_id: 'edge-od', namespace: '', version: '2.5.0' }],
    });
    const { unmount } = renderPage();
    expect(await screen.findByTestId('older-edges-warning')).toHaveTextContent('edge-old');
    expect(screen.getByTestId('no-personal-keys-warning')).toHaveTextContent('edge-od');
    unmount();

    getOlderProjectEdges.mockResolvedValue({ older: [], withoutPersonalKeys: [] });
    renderPage();
    await screen.findByTestId('setting-personal-keys');
    expect(screen.queryByTestId('older-edges-warning')).toBeNull();
    expect(screen.queryByTestId('no-personal-keys-warning')).toBeNull();
  });

  it('is read-only without global projects write', async () => {
    usePermissions.mockReturnValue({ can: (p) => p === 'projects:read' });
    renderPage();
    expect(await screen.findByTestId('setting-require-project')).toBeDisabled();
    expect(screen.getByTestId('project-settings-page-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('project-settings-save')).toBeNull();
  });

  it('shows the Enterprise prompt in Community Edition', async () => {
    getProjectSettings.mockRejectedValue(new EnterpriseFeatureError());
    renderPage();
    expect(await screen.findByText(/Projects/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByTestId('setting-personal-keys')).toBeNull());
    expect(getOlderProjectEdges).not.toHaveBeenCalled();
  });
});
