import React, { useState, useEffect } from 'react';
import {
  TextField,
  Box,
  Typography,
  Grid,
  Snackbar,
  Alert,
  AlertTitle,
  FormControl,
  InputLabel,
  Select,
  MenuItem,
  AccordionSummary,
  AccordionDetails,
  Button,
  Chip,
  Checkbox,
  ListItemText,
  FormHelperText,
} from '@mui/material';
import { useNavigate, useParams, Link } from 'react-router-dom';
import ArrowBackIcon from '@mui/icons-material/ArrowBack';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import LockIcon from '@mui/icons-material/Lock';
import StarIcon from '@mui/icons-material/Star';
import EditIcon from '@mui/icons-material/Edit';
import {
  SecondaryLinkButton,
  SecondaryOutlineButton,
  TitleBox,
  ContentBox,
  PrimaryButton,
  StyledAccordion,
} from '../../styles/sharedStyles';
import {
  useUnsavedForm,
  useConfirmNavigation,
} from '../../../components/unsaved-changes';
import pluginService, {
  PluginService,
  allowedPluginSources,
  pluginSourceError,
  pluginCommandHelp,
  pluginCommandPlaceholder,
} from '../../services/pluginService';
import usePluginPolicy from '../../hooks/usePluginPolicy';
import EdgeAvailabilitySection from '../common/EdgeAvailabilitySection';
import PublishSwitch from "../rbac/PublishSwitch";
import { P } from "../../rbac/permissions";
import { useIsEnterprise } from "../../context/EditionContext";
import { EndpointTokenAuthSection, useEndpointTokenAuthEditor } from "../token-auth/EndpointTokenAuthSection";
import PluginConfigurationSection from './PluginConfigurationSection';
import ScopeReviewSection from './ScopeReviewSection';
import AllowInternalHostSwitch from '../common/AllowInternalHostSwitch';

const PluginForm = ({ mode = 'create' }) => {
  const { policy } = usePluginPolicy();
  const allowedSources = allowedPluginSources(policy);
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = mode === 'edit' && id;
  
  const [formData, setFormData] = useState({
    name: '',
    description: '',
    command: '',
    config: {},
    hookType: '',                   // Primary hook (required)
    hookTypes: [],                  // Additional hooks
    manifestHookTypes: [],          // From manifest (read-only)
    hookTypesCustomized: false,     // User overrode manifest
    isActive: true,
    namespace: '',
    ociReference: '',
    loadImmediately: false,
    allowInternalHost: false,
  });
  
  const [errors, setErrors] = useState({});
  const [snackbar, setSnackbar] = useState({
    open: false,
    message: '',
    severity: 'success',
  });

  // Configuration as JSON string for editing
  const [configJson, setConfigJson] = useState('{}');
  const [configError, setConfigError] = useState(null);
  const [loaded, setLoaded] = useState(false);

  // Token authentication (Enterprise) on the plugin's custom endpoints:
  // shown for a plugin with the custom_endpoint hook, saved after the plugin.
  const isEnterprise = useIsEnterprise();
  const hasCustomEndpoints =
    formData.hookType === 'custom_endpoint' || formData.hookTypes.includes('custom_endpoint');
  const tokenAuth = useEndpointTokenAuthEditor({
    resource: 'plugins',
    id: isEdit ? id : undefined,
    active: isEnterprise && hasCustomEndpoints,
    permission: P.PLUGINS_WRITE,
  });

  // Unsaved-changes tracking. The raw configuration text is included so an
  // edit that is not (yet) valid JSON still counts as a change.
  const { markSaved } = useUnsavedForm(
    { ...formData, configJson, tokenAuth: tokenAuth.value },
    { ready: !isEdit || (loaded && tokenAuth.ready) }
  );
  const confirmNavigation = useConfirmNavigation();
  const handleCancel = () => confirmNavigation(() => navigate('/admin/plugins'));

  // Accordion expansion state
  const [accordionExpanded, setAccordionExpanded] = useState(false);

  // Command change detection state
  const [originalCommand, setOriginalCommand] = useState('');
  const [showScopeApproval, setShowScopeApproval] = useState(false);
  const [extractedScopes, setExtractedScopes] = useState([]);
  const [scopeLoading, setScopeLoading] = useState(false);

  useEffect(() => {
    if (isEdit) {
      fetchPlugin();
    }
  }, [id, isEdit]);

  // A different command is a different binary, whatever hooks the plugin
  // has: saving it withdraws the approval of its service scopes, and the form
  // asks for it again after the save. (The warning used to hang on a handler
  // no field called and on hook types the API does not return, so the step
  // never appeared: 6bg5.97.)
  const commandChanged = Boolean(isEdit) && loaded && formData.command !== originalCommand;

  const fetchPlugin = async () => {
    try {
      const plugin = await pluginService.getPlugin(id);
      if (plugin) {
        setFormData({
          name: plugin.name,
          description: plugin.description,
          command: plugin.command,
          config: plugin.config || {},
          hookType: plugin.hookType || '',
          hookTypes: plugin.hookTypes || [],
          manifestHookTypes: [], // Will be populated if we load metadata
          hookTypesCustomized: plugin.hookTypesCustomized || false,
          isActive: plugin.isActive,
          namespace: plugin.namespace === 'global' ? '' : plugin.namespace,
          ociReference: plugin.ociReference || '',
          loadImmediately: false,
          allowInternalHost: Boolean(plugin.allowInternalHost),
        });
        setConfigJson(JSON.stringify(plugin.config || {}, null, 2));

        // Store original command for change detection
        setOriginalCommand(plugin.command);
        setLoaded(true);
      }
    } catch (error) {
      console.error('Error fetching plugin:', error);
      setSnackbar({
        open: true,
        message: 'Failed to fetch plugin details',
        severity: 'error',
      });
    }
  };

  const handleChange = (e) => {
    const { name, value } = e.target;
    setFormData({ ...formData, [name]: value });
  };

  const handleSwitchChange = (field) => (event) => {
    setFormData(prev => ({
      ...prev,
      [field]: event.target.checked
    }));
  };

  const handleConfigChange = (configData) => {
    setConfigError(null);

    if (typeof configData === 'string') {
      // Handle raw JSON string (from JSON editor)
      const value = configData;
      setConfigJson(value);

      try {
        const parsed = JSON.parse(value);
        setFormData(prev => ({ ...prev, config: parsed }));
      } catch (err) {
        setConfigError('Invalid JSON format');
      }
    } else {
      // Handle parsed config object (from schema form)
      setFormData(prev => ({ ...prev, config: configData }));
      setConfigJson(JSON.stringify(configData || {}, null, 2));
    }
  };

  const handleAccordionChange = (event, isExpanded) => {
    setAccordionExpanded(isExpanded);
  };

  const handleNamespaceChange = (namespaces) => {
    // Convert array to comma-delimited string, or empty string for global
    const namespaceString = Array.isArray(namespaces) ? namespaces.join(', ') : namespaces;
    setFormData(prev => ({
      ...prev,
      namespace: namespaceString
    }));
  };

  // After a save that changed the command, the plugin is stored unapproved
  // and Studio has loaded the new binary: show what it declares.
  const reviewScopesAfterCommandChange = async () => {
    let scopes = [];
    try {
      const status = await pluginService.getPluginWorkflowStatus(id);
      scopes = status?.data?.attributes?.service_scopes || [];
    } catch (error) {
      console.error('Error loading the plugin scopes to review:', error);
    }
    setExtractedScopes(scopes);
    setShowScopeApproval(true);
  };

  const handleScopeApproval = async (approved) => {
    if (approved) {
      setScopeLoading(true);
      try {
        await pluginService.approvePluginScopes(id, true);
        setShowScopeApproval(false);
        navigate('/admin/plugins', {
          state: { snackbar: { message: 'Plugin updated and its scopes approved', severity: 'success' } },
        });
      } catch (error) {
        console.error('Error approving scopes:', error);
        setSnackbar({
          open: true,
          message: error.message || 'Failed to approve scopes',
          severity: 'error',
        });
      } finally {
        setScopeLoading(false);
      }
    } else {
      // Declined: the new command is saved and stays unapproved. Nothing is
      // reverted, and the review stays on screen so it can be approved later.
      setSnackbar({
        open: true,
        message: 'The plugin is saved with its new command but not approved: its service access stays off until its scopes are approved.',
        severity: 'warning',
      });
    }
  };

  const validateForm = () => {
    const newErrors = {};
    if (!formData.name.trim()) newErrors.name = 'Plugin name is required';

    // Validate command (auto-detect OCI vs local from prefix)
    if (!formData.command.trim()) {
      newErrors.command = 'Plugin command is required';
    } else if (formData.command.startsWith('oci://') && formData.ociReference && !formData.ociReference.trim()) {
      newErrors.command = 'OCI reference cannot be empty for OCI plugins';
    } else {
      const sourceError = pluginSourceError(formData.command, allowedSources);
      if (sourceError) newErrors.command = sourceError;
    }

    // Hook type is always required
    if (!formData.hookType) {
      newErrors.hookType = 'Primary hook type is required';
    }
    if (configError) newErrors.config = configError;

    setErrors(newErrors);
    return Object.keys(newErrors).length === 0;
  };

  const handleSubmit = async (event) => {
    event.preventDefault();

    if (!validateForm()) {
      return;
    }

    try {
      // Prepare submission data with hook types (camelCase for service layer)
      const submissionData = {
        name: formData.name,
        description: formData.description,
        command: formData.command,
        hookType: formData.hookType,
        hookTypes: formData.hookTypes.length > 0 ? formData.hookTypes : [formData.hookType],
        hookTypesCustomized: formData.hookTypesCustomized,
        config: formData.config,
        isActive: formData.isActive,
        namespace: formData.namespace,
        ociReference: formData.ociReference,
        allowInternalHost: formData.allowInternalHost,
      };

      let pluginId = isEdit ? id : null;
      if (isEdit) {
        await pluginService.updatePlugin(id, submissionData);
      } else {
        pluginId = (await pluginService.createPlugin(submissionData))?.id;
      }
      // The plugin exists now: a refused token authentication is reported,
      // not retried. Only a plugin with custom endpoints has any.
      const tokenAuthError = pluginId ? await tokenAuth.save(pluginId) : null;

      markSaved();
      if (isEdit && formData.command !== originalCommand) {
        // The save withdrew the approval of the plugin's service scopes
        // (another binary). Stay here for the re-approval step.
        setOriginalCommand(formData.command);
        await reviewScopesAfterCommandChange();
        setSnackbar({
          open: true,
          message: tokenAuthError
            ? `Plugin saved, but token authentication was not saved: ${tokenAuthError}. Its command changed, so review and approve its scopes.`
            : 'Plugin saved. Its command changed, so review and approve its scopes.',
          severity: tokenAuthError ? 'warning' : 'info',
        });
        return;
      }
      navigate('/admin/plugins', {
        state: {
          snackbar: tokenAuthError
            ? { message: `${isEdit ? 'Plugin updated' : 'Plugin created'}, but token authentication was not saved: ${tokenAuthError}`, severity: 'warning' }
            : { message: isEdit ? 'Plugin updated successfully' : 'Plugin created successfully', severity: 'success' },
        },
      });
    } catch (error) {
      console.error('Error saving plugin:', error);
      setSnackbar({
        open: true,
        message: 'Failed to save plugin. Please try again.',
        severity: 'error',
      });
    }
  };

  const handleCloseSnackbar = (event, reason) => {
    if (reason === 'clickaway') {
      return;
    }
    setSnackbar({ ...snackbar, open: false });
  };

  const availableHookTypes = pluginService.getAvailableHookTypes();

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          {isEdit ? 'Edit plugin' : 'Add plugin'}
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to="/admin/plugins"
          color="inherit"
        >
          Back to plugins
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          Plugins extend the microgateway with custom logic at various points in the request lifecycle.
          Each plugin is executed at a specific hook point (pre-auth, auth, post-auth, or response processing).
        </Typography>  
      </Box>
      <ContentBox>

        <Box component="form" onSubmit={handleSubmit}>
          <Grid container spacing={3}>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Plugin Name"
                name="name"
                value={formData.name}
                onChange={handleChange}
                error={!!errors.name}
                helperText={errors.name || 'Display name for the plugin'}
                required
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Description"
                name="description"
                value={formData.description}
                onChange={handleChange}
                multiline
                rows={3}
                helperText="Optional description of what this plugin does"
              />
            </Grid>
            {/* Primary Hook Type - Required */}
            <Grid item xs={12}>
              <FormControl fullWidth required error={!!errors.hookType}>
                <InputLabel id="pluginform-primary-hook-type-label">Primary Hook Type</InputLabel>
                <Select
                  labelId="pluginform-primary-hook-type-label"
                  name="hookType"
                  value={formData.hookType}
                  label="Primary Hook Type"
                  onChange={handleChange}
                  disabled={!formData.hookTypesCustomized && formData.manifestHookTypes.length > 0}
                >
                  {availableHookTypes.map((hookType) => (
                    <MenuItem key={hookType.value} value={hookType.value}>
                      <Box>
                        <Typography variant="body1">{hookType.label}</Typography>
                        <Typography variant="caption" color="textSecondary">
                          {PluginService.HOOK_TYPE_DESCRIPTIONS[hookType.value]}
                        </Typography>
                      </Box>
                    </MenuItem>
                  ))}
                </Select>
                {errors.hookType && (
                  <Typography variant="caption" color="error" sx={{ mt: 0.5, ml: 1.5 }}>
                    {errors.hookType}
                  </Typography>
                )}
                <FormHelperText>
                  {formData.manifestHookTypes.length > 0 && !formData.hookTypesCustomized
                    ? "From plugin manifest (click Customize to edit)"
                    : "The primary capability of this plugin"}
                </FormHelperText>
              </FormControl>
            </Grid>

            {/* Additional Hook Types */}
            <Grid item xs={12}>
              {!formData.hookTypesCustomized && formData.manifestHookTypes.length > 0 ? (
                <Box>
                  <Typography variant="body2" color="textSecondary" gutterBottom>
                    Plugin Capabilities (from manifest)
                  </Typography>
                  <Box display="flex" gap={1} flexWrap="wrap" mb={2}>
                    {formData.manifestHookTypes.map(hook => (
                      <Chip
                        key={hook}
                        label={PluginService.HOOK_TYPE_LABELS[hook] || hook}
                        color={hook === formData.hookType ? "primary" : "default"}
                        icon={hook === formData.hookType ? <StarIcon /> : <LockIcon />}
                        size="small"
                      />
                    ))}
                  </Box>
                  <Button
                    size="small"
                    variant="outlined"
                    startIcon={<EditIcon />}
                    onClick={() => {
                      setFormData(prev => ({
                        ...prev,
                        hookTypesCustomized: true,
                        hookTypes: [...prev.manifestHookTypes],
                      }));
                    }}
                  >
                    Customize Hook Types (Advanced)
                  </Button>
                </Box>
              ) : (
                <Box>
                  {formData.manifestHookTypes.length > 0 && (
                    <Alert severity="warning" sx={{ mb: 2 }}>
                      <AlertTitle>Customizing Hook Types</AlertTitle>
                      You are customizing hook types. Removing hooks declared in the manifest may cause the plugin to malfunction.
                      <Button
                        size="small"
                        onClick={() => {
                          setFormData(prev => ({
                            ...prev,
                            hookTypes: [...prev.manifestHookTypes],
                            hookType: prev.manifestHookTypes[0] || '',
                            hookTypesCustomized: false,
                          }));
                        }}
                        sx={{ ml: 2 }}
                      >
                        Reset to Manifest
                      </Button>
                    </Alert>
                  )}
                  <FormControl fullWidth>
                    <InputLabel id="pluginform-additional-hook-types-label">Additional Hook Types</InputLabel>
                    <Select
                      labelId="pluginform-additional-hook-types-label"
                      multiple
                      value={formData.hookTypes}
                      onChange={(e) => {
                        const selectedHooks = e.target.value;
                        setFormData(prev => ({
                          ...prev,
                          hookTypes: selectedHooks,
                          // Ensure primary hook is in the list
                          hookType: selectedHooks.includes(prev.hookType)
                            ? prev.hookType
                            : (selectedHooks[0] || ''),
                        }));
                      }}
                      renderValue={(selected) => (
                        <Box display="flex" gap={0.5} flexWrap="wrap">
                          {selected.map(hook => (
                            <Chip
                              key={hook}
                              label={PluginService.HOOK_TYPE_LABELS[hook] || hook}
                              size="small"
                            />
                          ))}
                        </Box>
                      )}
                    >
                      {availableHookTypes.map((hookType) => (
                        <MenuItem key={hookType.value} value={hookType.value}>
                          <Checkbox checked={formData.hookTypes.includes(hookType.value)} />
                          <ListItemText
                            primary={hookType.label}
                            secondary={PluginService.HOOK_TYPE_DESCRIPTIONS[hookType.value]}
                          />
                        </MenuItem>
                      ))}
                    </Select>
                    <FormHelperText>
                      Select all hook types this plugin implements
                    </FormHelperText>
                  </FormControl>
                </Box>
              )}
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Command"
                name="command"
                value={formData.command}
                onChange={handleChange}
                error={!!errors.command}
                helperText={
                  errors.command ||
                  pluginCommandHelp(allowedSources, Boolean(policy?.oci_require_signature))
                }
                placeholder={pluginCommandPlaceholder(allowedSources)}
                required
              />
            </Grid>
            <Grid item xs={12}>
              <AllowInternalHostSwitch
                checked={formData.allowInternalHost}
                onChange={(v) => setFormData((prev) => ({ ...prev, allowInternalHost: v }))}
                target="the plugin's registry or gRPC host"
              />
            </Grid>
            <Grid item xs={12}>
              <PublishSwitch
                permission={P.PLUGINS_PUBLISH}
                checked={formData.isActive}
                onChange={handleSwitchChange('isActive')}
                name="isActive"
                label="Active"
              />
            </Grid>
          </Grid>

          {/* Edge Availability Section */}
          <EdgeAvailabilitySection
            value={formData.namespace}
            onChange={handleNamespaceChange}
            defaultExpanded={false}
          />

          {/* Command Change Warning */}
          {commandChanged && (
            <Alert severity="warning" sx={{ mb: 3 }} data-testid="command-change-warning">
              <Typography variant="body2" fontWeight="medium">
                Command changed: scope re-approval required
              </Typography>
              <Typography variant="body2" sx={{ mt: 0.5 }}>
                A different command runs a different binary. Saving withdraws the approval of this
                plugin's service scopes and loads the new binary; you then review and approve the
                scopes it declares. Until you approve them its service access is off.
              </Typography>
            </Alert>
          )}

          {/* Scope Approval Section */}
          {showScopeApproval && (
            <Box data-testid="scope-reapproval" sx={{ mb: 3, p: 3, border: '1px solid', borderColor: 'divider', borderRadius: 1 }}>
              <ScopeReviewSection
                scopes={extractedScopes}
                onApprove={() => handleScopeApproval(true)}
                onDeny={() => handleScopeApproval(false)}
                loading={scopeLoading}
                disabled={scopeLoading}
              />
            </Box>
          )}

          {isEnterprise && hasCustomEndpoints && (
            <Box sx={{ mb: 3 }}>
              <EndpointTokenAuthSection {...tokenAuth.sectionProps} />
            </Box>
          )}

          {/* Configuration Section */}
          <StyledAccordion
            expanded={accordionExpanded}
            onChange={handleAccordionChange}
          >
            <AccordionSummary expandIcon={<ExpandMoreIcon />}>
              <Typography>Plugin Configuration</Typography>
            </AccordionSummary>
            <AccordionDetails>
              <PluginConfigurationSection
                pluginId={isEdit ? id : null}
                config={formData.config}
                onConfigChange={handleConfigChange}
                configError={configError}
                isEdit={isEdit}
              />
            </AccordionDetails>
          </StyledAccordion>

          <Box mt={4} display="flex" gap={2}>
            <SecondaryOutlineButton onClick={handleCancel}>
              Cancel
            </SecondaryOutlineButton>
            <PrimaryButton variant="contained" type="submit">
              {isEdit ? 'Update plugin' : 'Add plugin'}
            </PrimaryButton>
          </Box>
        </Box>
      </ContentBox>
      <Snackbar
        open={snackbar.open}
        autoHideDuration={6000}
        onClose={handleCloseSnackbar}
        anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}
      >
        <Alert
          onClose={handleCloseSnackbar}
          severity={snackbar.severity}
          sx={{ width: '100%' }}
        >
          {snackbar.message}
        </Alert>
      </Snackbar>
    </>
  );
};

export default PluginForm;