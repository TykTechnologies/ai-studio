import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import ProjectEdgeWarnings from './ProjectEdgeWarnings';

describe('ProjectEdgeWarnings', () => {
  it('shows nothing for empty lists', () => {
    const { container } = render(<ProjectEdgeWarnings />);
    expect(container).toBeEmptyDOMElement();
  });

  it('warns about older edges and edges without personal keys separately', () => {
    render(
      <ProjectEdgeWarnings
        older={[{ edge_id: 'edge-old', namespace: '', version: '2.1.0' }]}
        withoutPersonalKeys={[
          { edge_id: 'edge-a', namespace: 'eu', version: '2.4.0' },
          { edge_id: 'edge-b', namespace: 'us', version: '' },
        ]}
      />
    );
    expect(screen.getByTestId('older-edges-warning')).toHaveTextContent('1 edge gateway needs an upgrade');
    expect(screen.getByTestId('older-edges-warning')).toHaveTextContent(
      'ignore the X-Tyk-Project header (passing it on to the vendor)'
    );
    expect(screen.getByTestId('older-edge')).toHaveTextContent('edge-old (namespace global, version 2.1.0)');
    const noKeys = screen.getByTestId('no-personal-keys-warning');
    expect(noKeys).toHaveTextContent('2 edge gateways refuse personal keys');
    expect(noKeys).toHaveTextContent('EDGE_CREDENTIAL_SYNC=full');
    expect(screen.getAllByTestId('no-personal-keys-edge')[1]).toHaveTextContent('edge-b (namespace us, version unknown)');
  });
});
