import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom';
import ResetPassword from './ResetPassword';
import pubClient from '../../admin/utils/pubClient';
import { NO_SPECIAL, COMPLIANT } from '../../test-utils/passwordSamples';

jest.mock('../../admin/utils/pubClient', () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn() },
}));

jest.mock('../../config', () => ({ getConfig: jest.fn().mockReturnValue({}) }));

const mockNavigate = jest.fn();
jest.mock('react-router-dom', () => ({
  ...jest.requireActual('react-router-dom'),
  useNavigate: () => mockNavigate,
}));

const renderPage = () =>
  render(
    <MemoryRouter initialEntries={['/reset-password?token=tok']}>
      <ResetPassword />
    </MemoryRouter>
  );

const fill = (pw) => {
  fireEvent.change(screen.getByLabelText(/^New Password/), { target: { value: pw } });
  fireEvent.change(screen.getByLabelText(/^Confirm New Password/), { target: { value: pw } });
  fireEvent.click(screen.getByRole('button', { name: 'Reset Password' }));
};

describe('ResetPassword', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    jest.spyOn(console, 'log').mockImplementation(() => {});
    jest.spyOn(console, 'error').mockImplementation(() => {});
    pubClient.get.mockResolvedValue({ data: {} });
    pubClient.post.mockResolvedValue({ data: { message: 'Password reset successfully' } });
  });

  test('shows the shared criteria, including lowercase', async () => {
    renderPage();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    fireEvent.focus(screen.getByLabelText(/^New Password/));
    expect(screen.getByText('Contains a lowercase letter')).toBeInTheDocument();
    expect(screen.getByText('Contains a special character')).toBeInTheDocument();
  });

  test('a password with no special character is not submitted', async () => {
    renderPage();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    fill(NO_SPECIAL);
    await waitFor(() => {
      expect(screen.getByText('Please ensure all password criteria are met.')).toBeInTheDocument();
    });
    expect(pubClient.post).not.toHaveBeenCalled();
  });

  test('a compliant password is submitted', async () => {
    renderPage();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    fill(COMPLIANT);
    await waitFor(() => {
      expect(pubClient.post).toHaveBeenCalledWith('/auth/reset-password', {
        data: { type: 'reset-password', attributes: { token: 'tok', password: COMPLIANT } },
      });
    });
  });
});
