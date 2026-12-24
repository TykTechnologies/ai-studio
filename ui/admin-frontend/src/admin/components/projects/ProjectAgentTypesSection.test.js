import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import ProjectAgentTypesSection from './ProjectAgentTypesSection';
import { getProjectOlderEdges } from '../../services/projectsService';
import useAgentTypeCatalog from '../coding-agents/useAgentTypeCatalog';

jest.mock('../../services/projectsService', () => ({
  ...jest.requireActual('../../services/projectsService'),
  getProjectOlderEdges: jest.fn(),
}));
jest.mock('../coding-agents/useAgentTypeCatalog', () => jest.fn());

const edge = { edge_id: 'edge-old', namespace: 'eu', version: '2.3.0', status: 'connected' };

const renderSection = (attributes) => {
  const onSave = jest.fn();
  render(
    <ThemeProvider theme={adminTheme}>
      <ProjectAgentTypesSection project={{ id: '7', attributes }} onSave={onSave} />
    </ThemeProvider>
  );
  return { onSave };
};

const pick = async (text, option) => {
  const input = screen.getByLabelText('Agent types');
  fireEvent.change(input, { target: { value: text } });
  if (option) fireEvent.click(await screen.findByRole('option', { name: option }));
  else fireEvent.keyDown(input, { key: 'Enter' });
};

describe('ProjectAgentTypesSection', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    useAgentTypeCatalog.mockReturnValue([
      { id: 'claude_code', name: 'Claude Code' },
      { id: 'codex', name: 'Codex' },
    ]);
    getProjectOlderEdges.mockResolvedValue({ older: [], withoutPersonalKeys: [], withoutAgentTypes: [edge] });
  });

  it('says what is refused and which gateways apply it', () => {
    renderSection({});
    const section = screen.getByTestId('project-agent-types');
    expect(section).toHaveTextContent('Only verified agent types, from a token or the agent registry, are ever refused');
    expect(section).toHaveTextContent("applies to model calls through Microgateways, not to calls through Studio's own gateway");
  });

  it('saves types from the catalog and the action', async () => {
    const { onSave } = renderSection({ expected_agent_types: ['codex'], agent_type_mismatch_action: 'flag' });
    expect(screen.getByTestId('settings-save-agent-types')).toBeDisabled();
    await pick('Claude', 'Claude Code (claude_code)');
    fireEvent.mouseDown(screen.getByRole('combobox', { name: 'Calls of another type' }));
    fireEvent.click(await screen.findByRole('option', { name: 'Refuse when verified, else flag' }));
    fireEvent.click(screen.getByTestId('settings-save-agent-types'));
    expect(onSave).toHaveBeenCalledWith({ expected_agent_types: ['claude_code', 'codex'], agent_type_mismatch_action: 'refuse' });
  });

  it('takes a typed id when the caller may not read the catalog', async () => {
    useAgentTypeCatalog.mockReturnValue([]);
    const { onSave } = renderSection({});
    await pick(' our_bot ');
    fireEvent.click(screen.getByTestId('settings-save-agent-types'));
    expect(onSave).toHaveBeenCalledWith({ expected_agent_types: ['our_bot'], agent_type_mismatch_action: 'flag' });
  });

  it('adds typed text when the field loses focus', () => {
    const { onSave } = renderSection({});
    const input = screen.getByLabelText('Agent types');
    fireEvent.change(input, { target: { value: 'our_bot' } });
    expect(screen.getByTestId('settings-save-agent-types')).toBeEnabled();
    fireEvent.blur(input);
    expect(input).toHaveValue('');
    expect(screen.getByRole('button', { name: 'our_bot' })).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('settings-save-agent-types'));
    expect(onSave).toHaveBeenCalledWith({ expected_agent_types: ['our_bot'], agent_type_mismatch_action: 'flag' });
  });

  it('does not add an option that was only under the pointer', async () => {
    renderSection({});
    const input = screen.getByLabelText('Agent types');
    fireEvent.mouseDown(input);
    fireEvent.mouseMove(await screen.findByRole('option', { name: 'Codex (codex)' }));
    fireEvent.mouseOver(screen.getByRole('option', { name: 'Codex (codex)' }));
    fireEvent.blur(input);
    expect(screen.queryByRole('button', { name: 'Codex (codex)' })).toBeNull();
    expect(screen.getByTestId('settings-save-agent-types')).toBeDisabled();
  });

  it('lists the edges that ignore the setting, only while the project uses it', async () => {
    renderSection({ expected_agent_types: ['codex'] });
    expect(await screen.findByTestId('no-agent-types-warning')).toHaveTextContent('1 edge gateway needs an upgrade');
    expect(screen.getByTestId('no-agent-types-edge')).toHaveTextContent('edge-old (namespace eu, version 2.3.0)');
  });

  it('shows no edge warning for a project without expected types', async () => {
    renderSection({ expected_agent_types: [] });
    await waitFor(() => expect(getProjectOlderEdges).toHaveBeenCalledWith('7'));
    expect(screen.queryByTestId('no-agent-types-warning')).toBeNull();
  });
});
