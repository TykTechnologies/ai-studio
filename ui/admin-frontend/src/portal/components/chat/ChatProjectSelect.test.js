import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import ChatProjectSelect, { chargeableProjects } from './ChatProjectSelect';
import pubClient from '../../../admin/utils/pubClient';

jest.mock('../../../admin/utils/pubClient', () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn() },
}));

const membership = (id, name, status = 'active', projectStatus = 'active') => ({
  status,
  project: { type: 'projects', id: String(id), attributes: { name, budget_code: `C-${id}`, status: projectStatus } },
});

const answer = (projects, current = null) => {
  pubClient.get.mockImplementation((url) =>
    url === '/common/projects'
      ? Promise.resolve({ data: { data: projects } })
      : Promise.resolve({ data: { data: { session_id: 's1', project_id: current } } }),
  );
};

beforeEach(() => jest.clearAllMocks());

test('only active memberships of active projects can be charged', () => {
  const got = chargeableProjects([
    membership(1, 'Apollo'),
    membership(2, 'Paused', 'suspended'),
    membership(3, 'Old', 'active', 'archived'),
  ]);
  expect(got).toEqual([{ id: '1', name: 'Apollo', code: 'C-1' }]);
});

test('renders nothing in Community Edition', async () => {
  pubClient.get.mockRejectedValue({ response: { status: 402 } });
  const { container } = render(<ChatProjectSelect sessionId="s1" />);
  await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
  expect(container).toBeEmptyDOMElement();
});

test('renders nothing without a session', () => {
  const { container } = render(<ChatProjectSelect sessionId={undefined} />);
  expect(container).toBeEmptyDOMElement();
  expect(pubClient.get).not.toHaveBeenCalled();
});

test('shows the session project and charges another one', async () => {
  answer([membership(1, 'Apollo'), membership(2, 'Borealis')], 1);
  pubClient.put.mockResolvedValue({ data: {} });
  render(<ChatProjectSelect sessionId="s1" />);
  const select = await screen.findByRole('combobox');
  expect(select).toHaveTextContent('Apollo (C-1)');

  fireEvent.mouseDown(select);
  fireEvent.click(within(await screen.findByRole('listbox')).getByText('Borealis (C-2)'));
  await waitFor(() =>
    expect(pubClient.put).toHaveBeenCalledWith('/common/chat-sessions/s1/project', { project_id: 2 }),
  );

  fireEvent.mouseDown(screen.getByRole('combobox'));
  fireEvent.click(within(await screen.findByRole('listbox')).getByText('No project'));
  await waitFor(() =>
    expect(pubClient.put).toHaveBeenLastCalledWith('/common/chat-sessions/s1/project', { project_id: null }),
  );
});

test('a refused selection reverts', async () => {
  answer([membership(1, 'Apollo'), membership(2, 'Borealis')], 1);
  pubClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: 'not a member' }] } } });
  render(<ChatProjectSelect sessionId="s1" />);
  const select = await screen.findByRole('combobox');
  fireEvent.mouseDown(select);
  fireEvent.click(within(await screen.findByRole('listbox')).getByText('Borealis (C-2)'));
  await waitFor(() => expect(screen.getByRole('combobox')).toHaveTextContent('Apollo (C-1)'));
});
