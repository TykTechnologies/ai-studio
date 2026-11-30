import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import UserPasswordActions, { userHasPassword } from './UserPasswordActions';
import apiClient from '../../utils/apiClient';
import { NO_SPECIAL, COMPLIANT } from '../../../test-utils/passwordSamples';

jest.mock('../../utils/apiClient', () => ({
  __esModule: true,
  default: { post: jest.fn() },
}));

jest.mock('../../../config', () => ({ getConfig: jest.fn().mockReturnValue({}) }));

const user = (attributes = {}) => ({
  id: '42',
  attributes: { name: 'Pat', email: 'pat@example.com', auth_source: 'admin', ...attributes },
});

const openSetDialog = () => {
  fireEvent.click(screen.getByTestId('user-set-password'));
  return screen.getByTestId('set-password-dialog');
};

const type = (testId, value) => fireEvent.change(screen.getByTestId(testId), { target: { value } });

describe('UserPasswordActions', () => {
  beforeEach(() => jest.clearAllMocks());

  test('userHasPassword: not for service accounts or host users', () => {
    expect(userHasPassword({ auth_source: 'local' })).toBe(true);
    expect(userHasPassword({ auth_source: 'sso' })).toBe(true);
    expect(userHasPassword({ account_type: 'service' })).toBe(false);
    expect(userHasPassword({ auth_source: 'host' })).toBe(false);
  });

  test.each([
    ['a service account', { account_type: 'service' }],
    ['a host user', { auth_source: 'host' }],
  ])('renders nothing for %s', (_, attrs) => {
    const { container } = render(<UserPasswordActions user={user(attrs)} />);
    expect(container).toBeEmptyDOMElement();
  });

  test('blocks a weak password and a confirm mismatch, with the shared hints', () => {
    render(<UserPasswordActions user={user()} />);
    openSetDialog();
    expect(screen.getByText('Contains a special character')).toBeInTheDocument();

    type('set-password-input', NO_SPECIAL);
    type('set-password-confirm', NO_SPECIAL);
    expect(screen.getByTestId('password-criterion-special')).toHaveAttribute('data-met', 'false');
    expect(screen.getByTestId('set-password-save')).toBeDisabled();

    type('set-password-input', COMPLIANT);
    expect(screen.getByText('Passwords do not match')).toBeInTheDocument();
    expect(screen.getByTestId('set-password-save')).toBeDisabled();

    type('set-password-confirm', COMPLIANT);
    expect(screen.getByTestId('set-password-save')).toBeEnabled();
  });

  test('sets the password and shows a toast', async () => {
    apiClient.post.mockResolvedValue({ data: { data: {} } });
    const onMessage = jest.fn();
    render(<UserPasswordActions user={user()} onMessage={onMessage} />);
    openSetDialog();
    type('set-password-input', COMPLIANT);
    type('set-password-confirm', COMPLIANT);
    fireEvent.click(screen.getByTestId('set-password-save'));

    await waitFor(() => expect(onMessage).toHaveBeenCalledWith('Password set for Pat'));
    expect(apiClient.post).toHaveBeenCalledWith('/users/42/password', {
      data: { type: 'User', attributes: { password: COMPLIANT } },
    });
  });

  test('shows the server error in the dialog', async () => {
    apiClient.post.mockRejectedValue({
      response: { status: 403, data: { errors: [{ detail: "only an Owner can set or reset an Owner's password" }] } },
    });
    const onMessage = jest.fn();
    render(<UserPasswordActions user={user()} onMessage={onMessage} />);
    openSetDialog();
    type('set-password-input', COMPLIANT);
    type('set-password-confirm', COMPLIANT);
    fireEvent.click(screen.getByTestId('set-password-save'));

    expect(await screen.findByTestId('set-password-error')).toHaveTextContent("only an Owner can set or reset an Owner's password");
    expect(screen.getByTestId('set-password-dialog')).toBeInTheDocument();
    expect(onMessage).not.toHaveBeenCalled();
  });

  test('says so when the target is the caller', () => {
    render(<UserPasswordActions user={user()} isSelf />);
    openSetDialog();
    expect(screen.getByText(/changing your own password\. You stay signed in/)).toBeInTheDocument();
  });

  test('sends the reset email after confirmation and shows a toast', async () => {
    apiClient.post.mockResolvedValue({ data: { message: 'Password reset email sent' } });
    const onMessage = jest.fn();
    render(<UserPasswordActions user={user()} onMessage={onMessage} />);
    fireEvent.click(screen.getByTestId('user-send-password-reset'));
    expect(apiClient.post).not.toHaveBeenCalled();
    fireEvent.click(screen.getByTestId('send-reset-confirm'));

    await waitFor(() => expect(onMessage).toHaveBeenCalledWith('Password reset email sent to pat@example.com'));
    expect(apiClient.post).toHaveBeenCalledWith('/users/42/password-reset');
  });

  test('shows a reset-email server error in the dialog', async () => {
    apiClient.post.mockRejectedValue({ response: { status: 500, data: { errors: [{ detail: 'Failed to send the password reset email' }] } } });
    render(<UserPasswordActions user={user()} />);
    fireEvent.click(screen.getByTestId('user-send-password-reset'));
    fireEvent.click(screen.getByTestId('send-reset-confirm'));
    expect(await screen.findByTestId('send-reset-error')).toHaveTextContent('Failed to send the password reset email');
  });

  test('the reset email is not offered for a disabled user', () => {
    render(<UserPasswordActions user={user({ disabled: true })} />);
    expect(screen.getByTestId('user-send-password-reset')).toBeDisabled();
    expect(screen.getByTestId('user-set-password')).toBeEnabled();
  });

  test('an error from one dialog does not show in the other', async () => {
    apiClient.post.mockRejectedValueOnce({ response: { status: 500, data: { errors: [{ detail: 'Mail server down' }] } } });
    render(<UserPasswordActions user={user()} />);
    fireEvent.click(screen.getByTestId('user-send-password-reset'));
    fireEvent.click(screen.getByTestId('send-reset-confirm'));
    expect(await screen.findByTestId('send-reset-error')).toHaveTextContent('Mail server down');
    fireEvent.click(screen.getByText('Cancel'));

    openSetDialog();
    expect(screen.queryByTestId('set-password-error')).not.toBeInTheDocument();
  });
});
