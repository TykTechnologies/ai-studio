import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import '@testing-library/jest-dom';
import { ThemeProvider } from '@mui/material/styles';
import adminTheme from '../../theme';
import AssetImpactDialog, { impactSummary } from './AssetImpactDialog';

describe('AssetImpactDialog', () => {
  it('summarises the member Apps and those on edge gateways, which need no push', () => {
    expect(impactSummary({ member_apps: 1, edge_apps: 0 })).toBe('This change updates 1 member App now.');
    expect(impactSummary({ member_apps: 50, edge_apps: 3, namespaces: ['', 'eu'] })).toBe(
      'This change updates 50 member Apps now; 3 of them reach edge gateways in global, eu and change there within 5 minutes by default, without a push.'
    );
  });

  it('names the added assets member Apps do not get', () => {
    render(
      <ThemeProvider theme={adminTheme}>
        <AssetImpactDialog
          open
          impact={{ member_apps: 2, edge_apps: 0, added: [{ type: 'tool', id: '1', name: 'Generative UI', left_out: 'chat_only' }], removed: [] }}
          onConfirm={jest.fn()}
          onCancel={jest.fn()}
        />
      </ThemeProvider>
    );
    expect(screen.getByTestId('asset-impact-left-out')).toHaveTextContent(
      'Member Apps do not get Generative UI (chat only: REST and MCP access are off).'
    );
  });

  it('lists the added and removed assets and confirms', () => {
    const onConfirm = jest.fn();
    render(
      <ThemeProvider theme={adminTheme}>
        <AssetImpactDialog
          open
          impact={{
            member_apps: 2,
            edge_apps: 0,
            added: [{ type: 'llm', id: '1', name: 'GPT' }],
            removed: [{ type: 'tool', id: '9', name: 'Search' }],
          }}
          onConfirm={onConfirm}
          onCancel={jest.fn()}
        />
      </ThemeProvider>
    );
    expect(screen.getByTestId('asset-impact-summary')).toHaveTextContent('updates 2 member Apps');
    expect(screen.getByTestId('asset-impact-added')).toHaveTextContent('GPT (model provider)');
    expect(screen.getByTestId('asset-impact-removed')).toHaveTextContent('Search (tool)');
    expect(screen.queryByTestId('asset-impact-left-out')).toBeNull();
    fireEvent.click(screen.getByTestId('asset-impact-confirm'));
    expect(onConfirm).toHaveBeenCalled();
  });
});
