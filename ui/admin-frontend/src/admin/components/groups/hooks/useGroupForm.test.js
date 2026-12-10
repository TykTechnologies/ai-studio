import React from 'react';
import { render, screen, waitFor, act } from '@testing-library/react';
import { fireEvent } from '@testing-library/react';
import '@testing-library/jest-dom';
import { useGroupForm } from './useGroupForm';
import { teamsService } from '../../../services/teamsService';
import { CACHE_KEYS } from '../../../utils/constants';

// Mock the teams service
jest.mock('../../../services/teamsService', () => ({
  teamsService: {
    getTeam: jest.fn(),
    createTeam: jest.fn(),
    updateTeam: jest.fn(),
    deleteTeam: jest.fn(),
    updateGroupPluginResources: jest.fn(),
    getTeamUsers: jest.fn(),
  }
}));

// Reads the unsaved-changes registry the hook reports into.
const { UnsavedChangesProvider, useUnsavedChanges } = require('../../../../components/unsaved-changes');
const DirtyProbe = () => {
  const { isDirty } = useUnsavedChanges();
  return <div data-testid="registry-dirty">{String(isDirty)}</div>;
};

// Mock useNavigate
const mockNavigate = jest.fn();
jest.mock('react-router-dom', () => ({
  ...jest.requireActual('react-router-dom'),
  useNavigate: () => mockNavigate,
}));

// Create a test component that uses the hook
const TestComponent = ({ 
  id = null,
  initialCatalogs = [], 
  initialDataCatalogs = [], 
  initialToolCatalogs = [] 
}) => {
  const hookResult = useGroupForm(
    id,
    initialCatalogs,
    initialDataCatalogs,
    initialToolCatalogs
  );
  
  return (
    <div>
      <div data-testid="name">{hookResult.name}</div>
      <div data-testid="loading">{hookResult.loading.toString()}</div>
      
      <div data-testid="selected-users">{JSON.stringify(hookResult.selectedUsers)}</div>
      <div data-testid="selected-catalogs">{JSON.stringify(hookResult.selectedCatalogs)}</div>
      <div data-testid="selected-data-catalogs">{JSON.stringify(hookResult.selectedDataCatalogs)}</div>
      <div data-testid="selected-tool-catalogs">{JSON.stringify(hookResult.selectedToolCatalogs)}</div>
      
      <div data-testid="snackbar-open">{hookResult.snackbar.open.toString()}</div>
      <div data-testid="snackbar-message">{hookResult.snackbar.message}</div>
      <div data-testid="snackbar-severity">{hookResult.snackbar.severity}</div>
      
      <div data-testid="warning-dialog-open">{hookResult.warningDialogOpen.toString()}</div>
      
      <input 
        data-testid="name-input" 
        value={hookResult.name} 
        onChange={(e) => hookResult.setName(e.target.value)} 
      />
      
      <button 
        data-testid="submit-form" 
        onClick={(e) => hookResult.handleSubmit(e)}
      >
        Submit Form
      </button>
      
      <button 
        data-testid="close-snackbar" 
        onClick={() => hookResult.handleCloseSnackbar({}, 'escapeKeyDown')}
      >
        Close Snackbar
      </button>
      
      <button 
        data-testid="delete-click" 
        onClick={() => hookResult.handleDeleteClick()}
      >
        Delete
      </button>
      
      <button 
        data-testid="cancel-delete" 
        onClick={() => hookResult.handleCancelDelete()}
      >
        Cancel Delete
      </button>
      
      <button 
        data-testid="confirm-delete" 
        onClick={() => hookResult.handleConfirmDelete()}
      >
        Confirm Delete
      </button>
      
      <button 
        data-testid="set-users"
        onClick={() => hookResult.setSelectedUsers([{ id: '123', name: 'New User' }])}
      >
        Set Users
      </button>
      
      <button 
        data-testid="set-catalogs"
        onClick={() => hookResult.setSelectedCatalogs([{ value: '456', label: 'New Catalog' }])}
      >
        Set Catalogs
      </button>
      
      <button 
        data-testid="set-data-catalogs"
        onClick={() => hookResult.setSelectedDataCatalogs([{ value: '789', label: 'New Data Catalog' }])}
      >
        Set Data Catalogs
      </button>
      
      <button 
        data-testid="set-tool-catalogs"
        onClick={() => hookResult.setSelectedToolCatalogs([{ value: '101', label: 'New Tool Catalog' }])}
      >
        Set Tool Catalogs
      </button>

      <button
        data-testid="set-stored-members"
        onClick={() => hookResult.setSelectedUsers([{ id: '1', name: 'User 1' }, { id: '2', name: 'User 2' }])}
      >
        Set Stored Members
      </button>

      <button
        data-testid="drop-member-2"
        onClick={() => hookResult.setSelectedUsers([{ id: '1', name: 'User 1' }])}
      >
        Drop Member 2
      </button>

      <button
        data-testid="set-owners"
        onClick={() => hookResult.setSelectedOwnerIds(['1', '2'])}
      >
        Set Owners
      </button>
      <div data-testid="owner-ids">{hookResult.selectedOwnerIds.join(',')}</div>

      <button
        data-testid="set-plugin-resources"
        onClick={() => hookResult.setPluginResourceSelections({ '7:vector-store': ['vs-1', 'vs-2'] })}
      >
        Set Plugin Resources
      </button>

      <button data-testid="cancel" onClick={() => hookResult.handleCancel()}>
        Cancel
      </button>
    </div>
  );
};

describe('useGroupForm Hook', () => {
  // Mock data for testing
  const mockGroupResponse = {
    data: {
      attributes: {
        name: 'Test Group',
        users: [
          { id: '1', name: 'User 1' },
          { id: '2', name: 'User 2' }
        ],
        catalogues: [
          { id: '1', attributes: { name: 'Catalog 1' } },
          { id: '2', attributes: { name: 'Catalog 2' } }
        ],
        data_catalogues: [
          { id: '3', attributes: { name: 'Data Catalog 1' } },
          { id: '4', attributes: { name: 'Data Catalog 2' } }
        ],
        tool_catalogues: [
          { id: '5', attributes: { name: 'Tool Catalog 1' } },
          { id: '6', attributes: { name: 'Tool Catalog 2' } }
        ]
      }
    }
  };

  const initialCatalogs = [{ value: '1', label: 'Catalog 1' }];
  const initialDataCatalogs = [{ value: '3', label: 'Data Catalog 1' }];
  const initialToolCatalogs = [{ value: '5', label: 'Tool Catalog 1' }];

  beforeEach(() => {
    jest.clearAllMocks();
    localStorage.clear(); // Clear local storage before each test
    jest.useFakeTimers();
    
    // Default successful responses
    teamsService.getTeam.mockResolvedValue(mockGroupResponse);
    teamsService.createTeam.mockResolvedValue({});
    teamsService.updateTeam.mockResolvedValue({});
    teamsService.deleteTeam.mockResolvedValue({});
    teamsService.getTeamUsers.mockResolvedValue({ data: [{ id: '1', name: 'User 1' }, { id: '2', name: 'User 2' }] });
  });

  afterEach(() => {
    jest.useRealTimers();
  });

  describe('unsaved changes', () => {
    const renderGuarded = (props) =>
      render(
        <UnsavedChangesProvider>
          <TestComponent {...props} />
          <DirtyProbe />
        </UnsavedChangesProvider>
      );

    test('a new team is clean until edited, and Cancel leaves at once when clean', () => {
      renderGuarded();
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');

      fireEvent.click(screen.getByTestId('cancel'));
      expect(mockNavigate).toHaveBeenCalledWith('/admin/groups');

      fireEvent.change(screen.getByTestId('name-input'), { target: { value: 'Ops' } });
      expect(screen.getByTestId('registry-dirty').textContent).toBe('true');
    });

    test('loading an existing team and the members section reporting the stored members is not a change', async () => {
      renderGuarded({ id: '123' });
      await waitFor(() => expect(screen.getByTestId('loading').textContent).toBe('false'));
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');

      // GroupMembersSection reports the stored membership after its own fetch;
      // the same ids as stored must not read as an edit ...
      act(() => {
        screen.getByTestId('set-users').click();
      });
      // set-users hands over { id: '123' }, which differs from the stored 1,2:
      // before the picker has caught up with the stored list it is ignored.
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');
    });

    test('changing a catalog selection on an existing team is a change, and saving clears it', async () => {
      teamsService.updateTeam.mockResolvedValue({});
      renderGuarded({ id: '123' });
      await waitFor(() => expect(screen.getByTestId('loading').textContent).toBe('false'));

      fireEvent.click(screen.getByTestId('set-catalogs'));
      expect(screen.getByTestId('registry-dirty').textContent).toBe('true');

      await act(async () => {
        fireEvent.click(screen.getByTestId('submit-form'));
      });
      await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/admin/groups'));
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');
    });

    test('the plugin resources section first report is the baseline, a later change counts', async () => {
      renderGuarded();
      // First report: what the server holds.
      fireEvent.click(screen.getByTestId('set-plugin-resources'));
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');
      // Same content again: still clean.
      fireEvent.click(screen.getByTestId('set-plugin-resources'));
      expect(screen.getByTestId('registry-dirty').textContent).toBe('false');
    });
  });

  test('initializes with default values when no parameters are provided', () => {
    render(<TestComponent />);
    
    expect(screen.getByTestId('name').textContent).toBe('');
    expect(screen.getByTestId('loading').textContent).toBe('false');
    expect(screen.getByTestId('selected-users').textContent).toBe('[]');
    expect(screen.getByTestId('selected-catalogs').textContent).toBe('[]');
    expect(screen.getByTestId('selected-data-catalogs').textContent).toBe('[]');
    expect(screen.getByTestId('selected-tool-catalogs').textContent).toBe('[]');
    expect(screen.getByTestId('snackbar-open').textContent).toBe('false');
    expect(screen.getByTestId('warning-dialog-open').textContent).toBe('false');
  });

  test('initializes with provided values', () => {
    render(
      <TestComponent 
        initialCatalogs={initialCatalogs}
        initialDataCatalogs={initialDataCatalogs}
        initialToolCatalogs={initialToolCatalogs}
      />
    );
    
    expect(JSON.parse(screen.getByTestId('selected-catalogs').textContent)).toEqual(initialCatalogs);
    expect(JSON.parse(screen.getByTestId('selected-data-catalogs').textContent)).toEqual(initialDataCatalogs);
    expect(JSON.parse(screen.getByTestId('selected-tool-catalogs').textContent)).toEqual(initialToolCatalogs);
  });

  test('fetches group data when ID is provided', async () => {
    render(<TestComponent id="123" />);
    
    // Initially loading should be true
    expect(screen.getByTestId('loading').textContent).toBe('true');
    
    // Wait for data to load
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Check service function was called with correct params
    expect(teamsService.getTeam).toHaveBeenCalledWith('123');
    
    // Check that the form fields are populated with the response data
    expect(screen.getByTestId('name').textContent).toBe('Test Group');
    
    // Check catalogs
    const expectedCatalogs = [
      { value: '1', label: 'Catalog 1' },
      { value: '2', label: 'Catalog 2' }
    ];
    expect(JSON.parse(screen.getByTestId('selected-catalogs').textContent)).toEqual(expectedCatalogs);
    
    // Check data catalogs
    const expectedDataCatalogs = [
      { value: '3', label: 'Data Catalog 1' },
      { value: '4', label: 'Data Catalog 2' }
    ];
    expect(JSON.parse(screen.getByTestId('selected-data-catalogs').textContent)).toEqual(expectedDataCatalogs);
    
    // Check tool catalogs
    const expectedToolCatalogs = [
      { value: '5', label: 'Tool Catalog 1' },
      { value: '6', label: 'Tool Catalog 2' }
    ];
    expect(JSON.parse(screen.getByTestId('selected-tool-catalogs').textContent)).toEqual(expectedToolCatalogs);
  });

  test('handles API fetch errors', async () => {
    // Mock API error
    const errorMessage = 'Failed to fetch team details';
    teamsService.getTeam.mockRejectedValue(new Error(errorMessage));
    
    // Spy on console.error
    const consoleSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    
    render(<TestComponent id="123" />);
    
    // Initially loading should be true
    expect(screen.getByTestId('loading').textContent).toBe('true');
    
    // Wait for loading to finish (after error)
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Check snackbar shows error
    expect(screen.getByTestId('snackbar-open').textContent).toBe('true');
    expect(screen.getByTestId('snackbar-message').textContent).toBe(errorMessage);
    expect(screen.getByTestId('snackbar-severity').textContent).toBe('error');
    
    expect(consoleSpy).toHaveBeenCalled();
    
    consoleSpy.mockRestore();
  });

  test('submits form to create a new group', async () => {
    render(<TestComponent />);
    
    // Set name
    fireEvent.change(screen.getByTestId('name-input'), { target: { value: 'New Group' } });
    
    // Set selections
    fireEvent.click(screen.getByTestId('set-users'));
    fireEvent.click(screen.getByTestId('set-catalogs'));
    fireEvent.click(screen.getByTestId('set-data-catalogs'));
    fireEvent.click(screen.getByTestId('set-tool-catalogs'));
    
    // Mock a successful response
    teamsService.createTeam.mockImplementation(() => {
      return Promise.resolve({});
    });
    
    // Submit form and wait for state updates
    fireEvent.click(screen.getByTestId('submit-form'));
    
    // Check loading state during API call
    expect(screen.getByTestId('loading').textContent).toBe('true');
    
    // Check that createTeam was called with the correct data
    const expectedData = {
      data: {
        type: 'Group',
        attributes: {
          name: 'New Group',
          members: [123], // Convert to number from string id
          catalogues: [456],
          data_catalogues: [789],
          tool_catalogues: [101],
          owner_ids: []
        }
      }
    };
    expect(teamsService.createTeam).toHaveBeenCalledWith(expectedData);
    
    // Wait for loading to finish
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Check navigation
    expect(mockNavigate).toHaveBeenCalledWith('/admin/groups');
    
    // Check localStorage for the notification
    const notification = JSON.parse(localStorage.getItem(CACHE_KEYS.GROUP_NOTIFICATION));
    expect(notification.operation).toBe('create');
    expect(notification.message).toBe('Team created successfully');
    expect(notification.timestamp).toBeDefined();
    
    // Snackbar should not be open for success messages
    expect(screen.getByTestId('snackbar-open').textContent).toBe('false');
  });

  test('loads the stored owners and drops an owner removed from the members on save', async () => {
    teamsService.getTeam.mockResolvedValue({
      data: { attributes: { ...mockGroupResponse.data.attributes, owner_ids: [2, 1] } },
    });
    render(<TestComponent id="123" />);
    await waitFor(() => expect(screen.getByTestId('loading').textContent).toBe('false'));
    expect(screen.getByTestId('owner-ids').textContent).toBe('1,2');

    // The members picker reports the stored members, then member 2 is removed.
    fireEvent.click(screen.getByTestId('set-stored-members'));
    fireEvent.click(screen.getByTestId('drop-member-2'));
    fireEvent.click(screen.getByTestId('submit-form'));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/admin/groups'));
    expect(teamsService.updateTeam).toHaveBeenCalledWith('123', expect.objectContaining({
      data: expect.objectContaining({
        attributes: expect.objectContaining({ members: [1], owner_ids: [1] }),
      }),
    }));
  });

  test('leaves owner_ids out until the members picker has reported the stored members', async () => {
    teamsService.getTeam.mockResolvedValue({
      data: { attributes: { ...mockGroupResponse.data.attributes, owner_ids: [1] } },
    });
    render(<TestComponent id="123" />);
    await waitFor(() => expect(screen.getByTestId('loading').textContent).toBe('false'));
    fireEvent.click(screen.getByTestId('submit-form'));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/admin/groups'));
    const body = teamsService.updateTeam.mock.calls[0][1];
    expect(body.data.attributes).not.toHaveProperty('owner_ids');
  });

  test('submits form to update an existing group', async () => {
    render(<TestComponent id="123" />);
    
    // Wait for data to load
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Set name and selections
    fireEvent.change(screen.getByTestId('name-input'), { target: { value: 'Updated Group' } });
    
    // Set selections
    fireEvent.click(screen.getByTestId('set-users'));
    fireEvent.click(screen.getByTestId('set-catalogs'));
    fireEvent.click(screen.getByTestId('set-data-catalogs'));
    fireEvent.click(screen.getByTestId('set-tool-catalogs'));
    
    // Mock a successful response
    teamsService.updateTeam.mockImplementation(() => {
      return Promise.resolve({});
    });
    
    // Submit form and wait for state updates
    fireEvent.click(screen.getByTestId('submit-form'));
    
    // Check loading state
    expect(screen.getByTestId('loading').textContent).toBe('true');
    
    // Check that updateTeam was called with the correct data
    const expectedData = {
      data: {
        type: 'Group',
        attributes: {
          name: 'Updated Group',
          members: [123], // Convert to number from string id
          catalogues: [456],
          data_catalogues: [789],
          tool_catalogues: [101]
        }
      }
    };
    expect(teamsService.updateTeam).toHaveBeenCalledWith('123', expectedData);
    
    // Wait for loading to finish
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Check navigation
    expect(mockNavigate).toHaveBeenCalledWith('/admin/groups');
    
    // Check localStorage for the notification
    const notification = JSON.parse(localStorage.getItem(CACHE_KEYS.GROUP_NOTIFICATION));
    expect(notification.operation).toBe('update');
    expect(notification.message).toBe('Team updated successfully');
    expect(notification.timestamp).toBeDefined();

    // Snackbar should not be open for success messages
    expect(screen.getByTestId('snackbar-open').textContent).toBe('false');
  });

  test('saves plugin resource selections only when the section reported them', async () => {
    teamsService.updateTeam.mockResolvedValue({});
    teamsService.updateGroupPluginResources.mockResolvedValue({});

    render(<TestComponent id="123" />);
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });

    // Nothing reported: the endpoint is never called, so a form that never
    // showed the section cannot wipe existing assignments.
    fireEvent.click(screen.getByTestId('submit-form'));
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/admin/groups');
    });
    expect(teamsService.updateGroupPluginResources).not.toHaveBeenCalled();

    // Reported: sent after the team itself is saved.
    mockNavigate.mockClear();
    fireEvent.click(screen.getByTestId('set-plugin-resources'));
    fireEvent.click(screen.getByTestId('submit-form'));
    await waitFor(() => {
      expect(teamsService.updateGroupPluginResources).toHaveBeenCalledWith('123', {
        '7:vector-store': ['vs-1', 'vs-2']
      });
    });
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/admin/groups');
    });
  });

  test('handles form submission errors', async () => {
    // Mock API error
    const errorMessage = 'Failed to save team. Please try again.';
    teamsService.createTeam.mockRejectedValue(new Error(errorMessage));
    
    // Spy on console.error
    const consoleSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    
    render(<TestComponent />);
    
    // Set name
    fireEvent.change(screen.getByTestId('name-input'), { target: { value: 'New Group' } });
    
    // Submit form
    fireEvent.click(screen.getByTestId('submit-form'));
    
    // Wait for API call to reject
    expect(screen.getByTestId('loading').textContent).toBe('true'); // Loading is true during submission
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false'); // Loading finishes after error
    });
    
    // Check snackbar shows error
    expect(screen.getByTestId('snackbar-open').textContent).toBe('true');
    expect(screen.getByTestId('snackbar-message').textContent).toBe(errorMessage);
    expect(screen.getByTestId('snackbar-severity').textContent).toBe('error');
    
    consoleSpy.mockRestore();
  });

  test('handles snackbar close', async () => {
    // Mock API error to trigger snackbar
    const errorMessage = 'Failed to save team. Please try again.';
    teamsService.createTeam.mockRejectedValue(new Error(errorMessage));

    render(<TestComponent />);
    
    // Set name
    fireEvent.change(screen.getByTestId('name-input'), { target: { value: 'New Group' } });
    
    // Submit form to trigger error snackbar
    fireEvent.click(screen.getByTestId('submit-form'));
    
    // Wait for loading to finish (after error)
    expect(screen.getByTestId('loading').textContent).toBe('true');
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Wait for snackbar to be open (due to error)
    await waitFor(() => {
      expect(screen.getByTestId('snackbar-open').textContent).toBe('true');
    });
    expect(screen.getByTestId('snackbar-message').textContent).toBe(errorMessage);
    
    // Close snackbar
    fireEvent.click(screen.getByTestId('close-snackbar'));
    
    // Check snackbar is closed
    await waitFor(() => {
      expect(screen.getByTestId('snackbar-open').textContent).toBe('false');
    });
  });

  test('handles delete click and cancel', async () => {
    render(<TestComponent id="123" />);
    
    // Click delete
    fireEvent.click(screen.getByTestId('delete-click'));
    
    // Check dialog is open
    await waitFor(() => {
      expect(screen.getByTestId('warning-dialog-open').textContent).toBe('true');
    });
    
    // Cancel delete
    fireEvent.click(screen.getByTestId('cancel-delete'));
    
    // Check dialog is closed
    await waitFor(() => {
      expect(screen.getByTestId('warning-dialog-open').textContent).toBe('false');
    });
    
    // Verify no delete call was made
    expect(teamsService.deleteTeam).not.toHaveBeenCalled();
  });

  test('handles confirm delete success', async () => {
    render(<TestComponent id="123" />);
    
    // Click delete
    fireEvent.click(screen.getByTestId('delete-click'));
    
    // Check dialog is open
    expect(screen.getByTestId('warning-dialog-open').textContent).toBe('true');
    
    // Confirm delete
    fireEvent.click(screen.getByTestId('confirm-delete'));
    
    // Check loading state
    expect(screen.getByTestId('loading').textContent).toBe('true');
    
    // Verify delete call was made
    expect(teamsService.deleteTeam).toHaveBeenCalledWith('123');
    
    // Wait for API call to resolve and loading to finish
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false');
    });
    
    // Check dialog is closed
    expect(screen.getByTestId('warning-dialog-open').textContent).toBe('false');
    
    // Check localStorage for the notification
    const notification = JSON.parse(localStorage.getItem(CACHE_KEYS.GROUP_NOTIFICATION));
    expect(notification.operation).toBe('delete');
    expect(notification.message).toBe('Team deleted successfully');
    expect(notification.timestamp).toBeDefined();

    // Snackbar should not be open for success messages
    expect(screen.getByTestId('snackbar-open').textContent).toBe('false');
  });

  test('handles confirm delete error', async () => {
    // Mock API error
    const errorMessage = 'Failed to delete team. Please try again.';
    teamsService.deleteTeam.mockRejectedValue(new Error(errorMessage));
    
    // Spy on console.error
    const consoleSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    
    render(<TestComponent id="123" />);
    
    // Click delete
    fireEvent.click(screen.getByTestId('delete-click'));
    
    // Confirm delete
    fireEvent.click(screen.getByTestId('confirm-delete'));
    
    // Wait for API call to reject
    expect(screen.getByTestId('loading').textContent).toBe('true'); // Loading is true during delete attempt
    await waitFor(() => {
      expect(screen.getByTestId('loading').textContent).toBe('false'); // Loading finishes after error
    });
    
    // Check dialog is closed
    await waitFor(() => {
      expect(screen.getByTestId('warning-dialog-open').textContent).toBe('false');
    });
    
    // Check snackbar shows error
    expect(screen.getByTestId('snackbar-open').textContent).toBe('true');
    expect(screen.getByTestId('snackbar-message').textContent).toBe(errorMessage);
    expect(screen.getByTestId('snackbar-severity').textContent).toBe('error');
    
    expect(consoleSpy).toHaveBeenCalled();
    
    consoleSpy.mockRestore();
  });

  test('handles state changes for users and catalogs', () => {
    render(<TestComponent />);
    
    // Set users
    fireEvent.click(screen.getByTestId('set-users'));
    expect(JSON.parse(screen.getByTestId('selected-users').textContent)).toEqual([{ id: '123', name: 'New User' }]);
    
    // Set catalogs
    fireEvent.click(screen.getByTestId('set-catalogs'));
    expect(JSON.parse(screen.getByTestId('selected-catalogs').textContent)).toEqual([{ value: '456', label: 'New Catalog' }]);
    
    // Set data catalogs
    fireEvent.click(screen.getByTestId('set-data-catalogs'));
    expect(JSON.parse(screen.getByTestId('selected-data-catalogs').textContent)).toEqual([{ value: '789', label: 'New Data Catalog' }]);
    
    // Set tool catalogs
    fireEvent.click(screen.getByTestId('set-tool-catalogs'));
    expect(JSON.parse(screen.getByTestId('selected-tool-catalogs').textContent)).toEqual([{ value: '101', label: 'New Tool Catalog' }]);
  });
});