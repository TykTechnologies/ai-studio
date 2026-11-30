import * as userService from './userService';
import apiClient from '../utils/apiClient';

describe('userService', () => {
  describe('createUser', () => {
    it('should POST to /users with correct payload and return data', async () => {
      const mockUserData = {
        name: 'Test User',
        email: 'test@example.com',
        password: 'password123',
        isAdmin: true,
        showPortal: true,
        showChat: false
      };
      const expectedPayload = {
        data: {
          type: 'User',
          attributes: {
            name: 'Test User',
            email: 'test@example.com',
            password: 'password123',
            is_admin: true,
            show_portal: true,
            show_chat: false
          }
        }
      };
      const mockResponse = { data: { data: { id: 'user-1', ...mockUserData } } };
      jest.spyOn(apiClient, 'post').mockResolvedValueOnce(mockResponse);
      const result = await userService.createUser(mockUserData);
      expect(apiClient.post).toHaveBeenCalledWith('/users', expectedPayload);
      expect(result).toEqual(mockResponse.data.data);
    });

    it('should default show_chat to true if undefined', async () => {
      const mockUserData = {
        name: 'Test User',
        email: 'test@example.com',
        password: 'password123',
        isAdmin: false,
        showPortal: false
      };
      const expectedPayload = expect.objectContaining({
        data: expect.objectContaining({
          attributes: expect.objectContaining({ show_chat: true })
        })
      });
      jest.spyOn(apiClient, 'post').mockResolvedValueOnce({ data: { data: {} } });
      await userService.createUser(mockUserData);
      expect(apiClient.post).toHaveBeenCalledWith('/users', expectedPayload);
    });

    it('should throw handled error on failure', async () => {
      const error = new Error('fail');
      jest.spyOn(apiClient, 'post').mockRejectedValueOnce(error);
      jest.spyOn(require('./utils/errorHandler'), 'handleApiError').mockImplementation(e => new Error('handled'));
      await expect(userService.createUser({})).rejects.toThrow('handled');
    });
  });

  describe('updateUser', () => {
    it('should PATCH to /users/:id with correct payload and return data', async () => {
      const mockUserId = 'user-1';
      const mockUserData = {
        name: 'Updated User',
        email: 'updated@example.com',
        password: 'newpass',
        isAdmin: false,
        showPortal: false,
        showChat: true
      };
      const expectedPayload = {
        data: {
          type: 'User',
          attributes: {
            name: 'Updated User',
            email: 'updated@example.com',
            is_admin: false,
            show_portal: false,
            show_chat: true
          }
        }
      };
      const mockResponse = { data: { data: { id: mockUserId, ...mockUserData } } };
      jest.spyOn(apiClient, 'patch').mockResolvedValueOnce(mockResponse);
      const result = await userService.updateUser(mockUserId, mockUserData);
      expect(apiClient.patch).toHaveBeenCalledWith(`/users/${mockUserId}`, expectedPayload);
      expect(result).toEqual(mockResponse.data.data);
    });

    it('should default show_chat to true if undefined', async () => {
      const mockUserId = 'user-2';
      const mockUserData = {
        name: 'User',
        email: 'user@example.com',
        password: 'pw',
        isAdmin: false,
        showPortal: false
      };
      const expectedPayload = expect.objectContaining({
        data: expect.objectContaining({
          attributes: expect.objectContaining({ show_chat: true })
        })
      });
      jest.spyOn(apiClient, 'patch').mockResolvedValueOnce({ data: { data: {} } });
      await userService.updateUser(mockUserId, mockUserData);
      expect(apiClient.patch).toHaveBeenCalledWith(`/users/${mockUserId}`, expectedPayload);
    });

    it('should throw handled error on failure', async () => {
      const error = new Error('fail');
      jest.spyOn(apiClient, 'patch').mockRejectedValueOnce(error);
      jest.spyOn(require('./utils/errorHandler'), 'handleApiError').mockImplementation(e => new Error('handled'));
      await expect(userService.updateUser('id', {})).rejects.toThrow('handled');
    });
  });

  describe('sendPasswordResetEmail', () => {
    it('should POST to /users/:id/password-reset', async () => {
      jest.spyOn(apiClient, 'post').mockResolvedValueOnce({ data: { message: 'Password reset email sent' } });
      const result = await userService.sendPasswordResetEmail('user-1');
      expect(apiClient.post).toHaveBeenCalledWith('/users/user-1/password-reset');
      expect(result).toEqual({ message: 'Password reset email sent' });
    });

    it('should throw handled error on failure', async () => {
      jest.spyOn(apiClient, 'post').mockRejectedValueOnce(new Error('fail'));
      jest.spyOn(require('./utils/errorHandler'), 'handleApiError').mockImplementation(e => new Error('handled'));
      await expect(userService.sendPasswordResetEmail('id')).rejects.toThrow('handled');
    });
  });

  describe('setUserPassword', () => {
    it('should POST the password to /users/:id/password', async () => {
      const mockResponse = { data: { data: { id: 'user-1' } } };
      jest.spyOn(apiClient, 'post').mockResolvedValueOnce(mockResponse);
      const result = await userService.setUserPassword('user-1', 'New-passw0rd!');
      expect(apiClient.post).toHaveBeenCalledWith('/users/user-1/password', {
        data: { type: 'User', attributes: { password: 'New-passw0rd!' } },
      });
      expect(result).toEqual(mockResponse.data.data);
    });

    it('should throw handled error on failure', async () => {
      jest.spyOn(apiClient, 'post').mockRejectedValueOnce(new Error('fail'));
      jest.spyOn(require('./utils/errorHandler'), 'handleApiError').mockImplementation(e => new Error('handled'));
      await expect(userService.setUserPassword('id', 'x')).rejects.toThrow('handled');
    });
  });
});
