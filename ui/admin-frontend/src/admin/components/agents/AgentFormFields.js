import React from 'react';
import { Link as RouterLink } from 'react-router-dom';
import PublishSwitch from "../rbac/PublishSwitch";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import {
  Box,
  Typography,
  TextField,
  FormControl,
  InputLabel,
  Select,
  MenuItem,
  Checkbox,
  Chip,
  OutlinedInput,
  Divider,
  Link as MuiLink,
} from '@mui/material';

/**
 * Reusable form fields component for agent creation/editing
 * Can be used in both standalone AgentForm and wizard Step4AgentConfiguration
 */
const AgentFormFields = ({
  formData,
  onFieldChange,
  plugins = [],
  apps = [],
  groups = [],
  configJson = '{}',
  onConfigChange,
  configSchema = null,
  showPluginField = true,
  disabled = false,
  // The agent's Workspace, for the Active switch (publish there); null while
  // it is not chosen yet (publish anywhere). Omitted: the global permission.
  workspaceId,
  // false while the App list is loading, so a stored App is not called
  // hidden before the list arrives.
  appsLoaded = true,
}) => {
  const { rbacEnabled } = usePermissions();
  const handleChange = (field, value) => {
    onFieldChange(field, value);
  };

  // The App list holds only the Apps the caller can see (the server hides
  // those in other Workspaces). An agent bound to one of those keeps it: it
  // is offered under a neutral label and sent back unchanged.
  const hiddenAppId =
    appsLoaded &&
    formData.appId !== undefined &&
    formData.appId !== null &&
    formData.appId !== '' &&
    !apps.some((app) => String(app.id) === String(formData.appId))
      ? formData.appId
      : null;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
      {/* Basic Information */}
      <Typography variant="headingMedium">Basic Information</Typography>

      <TextField
        label="Name"
        required
        fullWidth
        value={formData.name || ''}
        onChange={(e) => handleChange('name', e.target.value)}
        helperText="A descriptive name for this managed agent"
        disabled={disabled}
      />

      <TextField
        label="Description"
        fullWidth
        multiline
        rows={3}
        value={formData.description || ''}
        onChange={(e) => handleChange('description', e.target.value)}
        helperText="Optional description of what this managed agent does"
        disabled={disabled}
      />

      <Divider />

      {/* Agent Configuration */}
      <Typography variant="headingMedium">Managed Agent Configuration</Typography>

      {showPluginField && (
        <FormControl fullWidth required>
          <InputLabel id="agentformfields-plugin-label">Plugin</InputLabel>
          <Select
            labelId="agentformfields-plugin-label"
            value={formData.pluginId || ''}
            label="Plugin"
            onChange={(e) => handleChange('pluginId', e.target.value)}
            disabled={disabled}
          >
            {plugins.map(plugin => (
              <MenuItem key={plugin.id} value={plugin.id}>
                {plugin.name}
                {!plugin.isActive && ' (Inactive)'}
              </MenuItem>
            ))}
          </Select>
          {plugins.length === 0 && (
            <Typography variant="bodySmallDefault" color="text.secondary" sx={{ mt: 1 }}>
              {/* "Install an agent plugin first" was the whole guidance, with no
                  indication of where installing one happens. */}
              No agent plugins available. A managed agent needs an agent-capability
              plugin installed before it can be created &mdash; add one from{' '}
              <MuiLink component={RouterLink} to="/admin/plugins">
                Plugins
              </MuiLink>
              , then return here.
            </Typography>
          )}
        </FormControl>
      )}

      <FormControl fullWidth required>
        <InputLabel id="agentformfields-app-label">App</InputLabel>
        <Select
          labelId="agentformfields-app-label"
          value={formData.appId || ''}
          label="App"
          onChange={(e) => handleChange('appId', e.target.value)}
          disabled={disabled}
        >
          {apps.map(app => (
            <MenuItem key={app.id} value={app.id}>
              {app.attributes?.name || `App ${app.id}`}
            </MenuItem>
          ))}
          {hiddenAppId !== null && (
            <MenuItem key={`hidden-${hiddenAppId}`} value={hiddenAppId}>
              {rbacEnabled ? 'App in another Workspace' : `App ${hiddenAppId}`}
            </MenuItem>
          )}
        </Select>
        <Typography variant="bodySmallDefault" color="text.secondary" sx={{ mt: 1 }}>
          The app provides model providers, tools, and datasources for the managed agent
        </Typography>
      </FormControl>

      {/* Plugin Configuration */}
      {configSchema && (
        <Box>
          <Typography variant="bodyMedium" gutterBottom>
            Plugin Configuration
          </Typography>
          <Typography variant="bodySmallDefault" color="text.secondary" sx={{ mb: 2 }}>
            {configSchema.description || 'Plugin-specific configuration'}
          </Typography>
        </Box>
      )}

      <TextField
        label="Configuration (JSON)"
        fullWidth
        multiline
        rows={8}
        value={configJson}
        onChange={(e) => onConfigChange(e.target.value)}
        helperText="Plugin-specific configuration in JSON format"
        error={(() => {
          try {
            JSON.parse(configJson);
            return false;
          } catch {
            return true;
          }
        })()}
        sx={{ fontFamily: 'monospace' }}
        disabled={disabled}
      />

      <Divider />

      {/* Access Control */}
      <Typography variant="headingMedium">Access Control</Typography>

      <FormControl fullWidth>
        <InputLabel id="agentformfields-teams-label">Teams</InputLabel>
        <Select
          labelId="agentformfields-teams-label"
          multiple
          value={formData.groupIds || []}
          onChange={(e) => handleChange('groupIds', e.target.value)}
          input={<OutlinedInput label="Teams" />}
          renderValue={(selected) => (
            <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
              {selected.map((groupId) => {
                const group = groups.find(g => g.id === groupId);
                return (
                  <Chip
                    key={groupId}
                    label={group?.attributes?.name || `Team ${groupId}`}
                    size="small"
                  />
                );
              })}
            </Box>
          )}
          disabled={disabled}
        >
          {groups.map((group) => (
            <MenuItem key={group.id} value={group.id}>
              <Checkbox checked={(formData.groupIds || []).indexOf(group.id) > -1} />
              {group.attributes?.name || `Team ${group.id}`}
            </MenuItem>
          ))}
        </Select>
        <Typography variant="bodySmallDefault" color="text.secondary" sx={{ mt: 1 }}>
          Leave empty to make the managed agent available to all users
        </Typography>
      </FormControl>

      <Divider />

      {/* Settings */}
      <Typography variant="headingMedium">Settings</Typography>

      <PublishSwitch
        permission={P.AGENTS_PUBLISH}
        workspaceId={workspaceId}
        control="checkbox"
        checked={formData.isActive !== undefined ? formData.isActive : true}
        onChange={(e) => handleChange('isActive', e.target.checked)}
        disabled={disabled}
        name="isActive"
        label="Active"
      />
    </Box>
  );
};

export default AgentFormFields;
