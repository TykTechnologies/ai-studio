import React, { useState, useEffect } from 'react';
import {
  Box,
  Paper,
  Typography,
  Grid,
  Chip,
  Card,
  CardContent,
  IconButton,
  Tooltip,
  Divider,
  Alert,
  CircularProgress,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  Button,
} from '@mui/material';
import {
  ArrowBack as BackIcon,
  Edit as EditIcon,
  Delete as DeleteIcon,
  Star as StarIcon,
  Warning as WarningIcon,
  Upgrade as UpgradeIcon,
} from '@mui/icons-material';
import { useParams, useNavigate, Link } from 'react-router-dom';
import pluginService, { PluginService } from '../../services/pluginService';
import agentService from '../../services/agentService';
import { isAgentPlugin } from '../../constants/agentTypes';
import PluginSchedules from './PluginSchedules';
import PluginUpgradeDialog from './PluginUpgradeDialog';
import { usePermissions } from '../../context/PermissionsContext';
import Can from '../rbac/Can';
import { P } from '../../rbac/permissions';
import AuthPluginsSection from '../common/AuthPluginsSection';
import { EndpointTokenAuthSummary } from '../token-auth/EndpointTokenAuthSection';
import { useIsEnterprise } from '../../context/EditionContext';
import {
  TitleBox,
  ContentBox,
  SecondaryLinkButton,
  PrimaryButton,
  DangerButton,
} from '../../styles/sharedStyles';

const PluginDetail = () => {
  const isEnterprise = useIsEnterprise();
  const { id } = useParams();
  const navigate = useNavigate();

  const [plugin, setPlugin] = useState(null);
  const [agents, setAgents] = useState([]);
  const [loading, setLoading] = useState(true);
  const [agentsLoading, setAgentsLoading] = useState(false);
  const [agentsError, setAgentsError] = useState(null);
  const [error, setError] = useState(null);
  const [upgradeOpen, setUpgradeOpen] = useState(false);
  const [upgradeNotice, setUpgradeNotice] = useState(null);
  const { can, canAnywhere } = usePermissions();
  const canUpgrade = can(P.PLUGINS_WRITE);
  // Managed agents live in Workspaces: reading them in one is enough.
  const canReadAgents = canAnywhere(P.AGENTS_READ);

  useEffect(() => {
    fetchPlugin();
  }, [id]);

  const handleUpgraded = (result) => {
    setUpgradeOpen(false);
    setUpgradeNotice(
      result?.affects_edges
        ? `Now on v${result?.to_version}. Push the configuration to update edge gateways.`
        : `Now on v${result?.to_version}.`
    );
    fetchPlugin();
  };

  const fetchPlugin = async () => {
    setLoading(true);
    setError(null);

    try {
      const result = await pluginService.getPlugin(id);
      setPlugin(result);

      // If this is an agent plugin, fetch associated agents
      if (isAgentPlugin(result) && canReadAgents) {
        fetchAgents();
      }
    } catch (err) {
      console.error('Error fetching plugin:', err);
      setError(err.message);
    } finally {
      setLoading(false);
    }
  };

  const fetchAgents = async () => {
    setAgentsLoading(true);
    setAgentsError(null);
    try {
      // Fetch agents for this plugin
      const result = await agentService.listAgents(1, 100);
      const pluginAgents = result.data.filter(agent => agent.pluginId === parseInt(id));
      setAgents(pluginAgents);
    } catch (err) {
      console.error('Error fetching agents:', err);
      setAgentsError(err.message);
    } finally {
      setAgentsLoading(false);
    }
  };

  const handleEdit = () => {
    navigate(`/admin/plugins/${id}/edit`);
  };

  const handleDelete = async () => {
    if (window.confirm(`Are you sure you want to delete the plugin "${plugin.name}"?`)) {
      try {
        await pluginService.deletePlugin(id);
        navigate('/admin/plugins');
      } catch (err) {
        setError(err.message);
      }
    }
  };

  // Helper functions for hook types
  const getAllHookTypes = (plugin) => {
    const hookSet = new Set();
    if (plugin.hookType) hookSet.add(plugin.hookType);
    if (plugin.hookTypes) {
      plugin.hookTypes.forEach(h => hookSet.add(h));
    }
    return Array.from(hookSet);
  };

  const getCapabilityCategory = (plugin) => {
    const hooks = getAllHookTypes(plugin);
    const hasGateway = hooks.some(h =>
      ['pre_auth', 'auth', 'post_auth', 'on_response', 'data_collection'].includes(h)
    );
    const hasUI = hooks.includes('studio_ui');
    const hasAgent = hooks.includes('agent');

    if (hasGateway && hasUI && hasAgent) return 'Full-Stack Plugin';
    if (hasGateway && hasUI) return 'Gateway + UI';
    if (hasGateway && hasAgent) return 'Gateway + Agent';
    if (hasUI && hasAgent) return 'Agent + UI';
    if (hasGateway) return 'Gateway Plugin';
    if (hasUI) return 'UI Extension';
    if (hasAgent) return 'Agent Plugin';
    return 'Uncategorized';
  };

  const formatTimestamp = (timestamp) => {
    if (!timestamp) return 'Unknown';
    return new Date(timestamp).toLocaleString();
  };

  const renderConfiguration = (config) => {
    if (!config || Object.keys(config).length === 0) {
      return (
        <Typography variant="body2" color="textSecondary">
          No configuration specified
        </Typography>
      );
    }

    return (
      <Box sx={{ 
        backgroundColor: 'grey.50', 
        p: 2, 
        borderRadius: 1,
        fontFamily: 'monospace',
        fontSize: '0.875rem',
        overflow: 'auto'
      }}>
        <pre style={{ margin: 0, whiteSpace: 'pre-wrap' }}>
          {JSON.stringify(config, null, 2)}
        </pre>
      </Box>
    );
  };

  const renderLLMAssociations = (llms) => {
    if (!llms || llms.length === 0) {
      return (
        <Typography variant="body2" color="textSecondary">
          This plugin is not associated with any model providers
        </Typography>
      );
    }

    return (
      <TableContainer>
        <Table size="small">
          <TableHead>
            <TableRow>
              <TableCell>Model Provider Name</TableCell>
              <TableCell>Vendor</TableCell>
              <TableCell>Status</TableCell>
              <TableCell>Actions</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {llms.map((llm) => (
              <TableRow key={llm.id}>
                <TableCell>
                  <Typography variant="body2" fontWeight="medium">
                    {llm.name}
                  </Typography>
                </TableCell>
                <TableCell>
                  <Typography variant="body2" color="textSecondary">
                    {llm.vendor}
                  </Typography>
                </TableCell>
                <TableCell>
                  <Chip
                    label={llm.isActive ? 'Active' : 'Inactive'}
                    size="small"
                    color={llm.isActive ? 'success' : 'default'}
                    variant={llm.isActive ? 'filled' : 'outlined'}
                  />
                </TableCell>
                <TableCell>
                  <Button
                    component={Link}
                    to={`/admin/llms/${llm.id}`}
                    size="small"
                    variant="outlined"
                  >
                    View Model Provider
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
    );
  };

  const renderAgentAssociations = () => {
    if (agentsLoading) {
      return (
        <Box display="flex" justifyContent="center" p={2}>
          <CircularProgress size={24} />
        </Box>
      );
    }

    if (agentsError) {
      return (
        <Alert severity="error">
          Could not load the managed agents: {agentsError}
        </Alert>
      );
    }

    if (!agents || agents.length === 0) {
      return (
        <Box>
          <Typography variant="body2" color="textSecondary" mb={2}>
            No managed agents using this plugin
          </Typography>
          <Can permission={P.AGENTS_WRITE} anywhere>
            <Button
              variant="contained"
              color="primary"
              size="small"
              onClick={() => navigate('/admin/agents/new')}
            >
              Create Managed Agent
            </Button>
          </Can>
        </Box>
      );
    }

    return (
      <Box>
        <TableContainer>
          <Table size="small">
            <TableHead>
              <TableRow>
                <TableCell>Managed Agent Name</TableCell>
                <TableCell>App</TableCell>
                <TableCell>Status</TableCell>
                <TableCell>Actions</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {agents.map((agent) => (
                <TableRow key={agent.id}>
                  <TableCell>
                    <Typography variant="body2" fontWeight="medium">
                      {agent.name}
                    </Typography>
                  </TableCell>
                  <TableCell>
                    <Typography variant="body2" color="textSecondary">
                      {agent.app?.name || 'Unknown'}
                    </Typography>
                  </TableCell>
                  <TableCell>
                    <Chip
                      label={agent.isActive ? 'Active' : 'Inactive'}
                      size="small"
                      color={agent.isActive ? 'success' : 'default'}
                      variant={agent.isActive ? 'filled' : 'outlined'}
                    />
                  </TableCell>
                  <TableCell>
                    <Button
                      component={Link}
                      to={`/admin/agents/${agent.id}`}
                      size="small"
                      variant="outlined"
                    >
                      View Managed Agent
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
        <Box mt={2}>
          <Can permission={P.AGENTS_WRITE} anywhere>
            <Button
              variant="outlined"
              size="small"
              onClick={() => navigate('/admin/agents/new')}
            >
              Create Another Managed Agent
            </Button>
          </Can>
        </Box>
      </Box>
    );
  };

  if (loading) {
    return (
      <Box display="flex" justifyContent="center" alignItems="center" minHeight="400px">
        <CircularProgress />
      </Box>
    );
  }

  if (error && !plugin) {
    return (
      <Box>
        <TitleBox>
          <Box display="flex" alignItems="center" gap={2}>
            <SecondaryLinkButton
              component={Link}
              to="/admin/plugins"
              startIcon={<BackIcon />}
            >
              Back to Plugins
            </SecondaryLinkButton>
            <Typography variant="h4">Plugin Details</Typography>
          </Box>
        </TitleBox>
        <ContentBox>
          <Alert severity="error">
            {error}
          </Alert>
        </ContentBox>
      </Box>
    );
  }

  if (!plugin) {
    return (
      <Box>
        <TitleBox>
          <Box display="flex" alignItems="center" gap={2}>
            <SecondaryLinkButton
              component={Link}
              to="/admin/plugins"
              startIcon={<BackIcon />}
            >
              Back to Plugins
            </SecondaryLinkButton>
            <Typography variant="h4">Plugin Not Found</Typography>
          </Box>
        </TitleBox>
        <ContentBox>
          <Alert severity="warning">
            Plugin not found or you don't have permission to view it.
          </Alert>
        </ContentBox>
      </Box>
    );
  }

  return (
    <Box>
      <TitleBox top="var(--studio-header-height)">
        <Box display="flex" alignItems="center" gap={2}>
          <Typography variant="headingXLarge">
            {plugin.name}
          </Typography>
          <Chip
            label={plugin.isActive ? 'Active' : 'Inactive'}
            color={plugin.isActive ? 'success' : 'default'}
            variant={plugin.isActive ? 'filled' : 'outlined'}
          />
        </Box>
        <SecondaryLinkButton
          component={Link}
          to="/admin/plugins"
          startIcon={<BackIcon />}
        >
          Back to Plugins
        </SecondaryLinkButton>
      </TitleBox>

      <Box sx={{ p: 3 }}>
        {error && (
          <Alert severity="error" sx={{ mb: 3 }}>
            {error}
          </Alert>
        )}

        {upgradeNotice && (
          <Alert severity="success" sx={{ mb: 3 }} onClose={() => setUpgradeNotice(null)}>
            {upgradeNotice}
          </Alert>
        )}

        {plugin.marketplace?.updateAvailable && (
          <Alert
            severity="info"
            icon={<UpgradeIcon fontSize="inherit" />}
            sx={{ mb: 3 }}
            action={canUpgrade ? (
              <Button color="inherit" size="small" onClick={() => setUpgradeOpen(true)}>
                Upgrade
              </Button>
            ) : null}
          >
            Version {plugin.marketplace.availableVersion} is available in the marketplace
            {plugin.version ? ` (installed: ${plugin.version})` : ''}. Upgrading keeps this plugin&apos;s
            configuration and data.
          </Alert>
        )}

        <Grid container spacing={3}>
          {/* Basic Information */}
          <Grid item xs={12} md={6}>
            <Card>
              <CardContent>
                <Typography variant="h6" gutterBottom>
                  Basic Information
                </Typography>
                <Divider sx={{ mb: 2 }} />
                
                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Plugin Name
                  </Typography>
                  <Typography variant="body1" fontWeight="medium">
                    {plugin.name}
                  </Typography>
                </Box>

                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Description
                  </Typography>
                  <Typography variant="body1">
                    {plugin.description || 'No description provided'}
                  </Typography>
                </Box>

                <Box mb={3}>
                  <Typography variant="h6" gutterBottom>
                    Capabilities
                  </Typography>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary" gutterBottom>
                      Category
                    </Typography>
                    <Chip
                      label={getCapabilityCategory(plugin)}
                      color="primary"
                      sx={{ fontWeight: 'bold' }}
                    />
                  </Box>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary" gutterBottom>
                      Hook Types
                    </Typography>
                    <Box display="flex" gap={1} flexWrap="wrap">
                      {getAllHookTypes(plugin).map(hook => (
                        <Chip
                          key={hook}
                          label={PluginService.HOOK_TYPE_LABELS[hook] || hook}
                          size="small"
                          variant={hook === plugin.hookType ? "filled" : "outlined"}
                          color={hook === plugin.hookType ? "primary" : "default"}
                          icon={hook === plugin.hookType ? <StarIcon /> : null}
                        />
                      ))}
                    </Box>
                    {plugin.hookTypesCustomized && (
                      <Box mt={1}>
                        <Chip
                          icon={<WarningIcon />}
                          label="Customized (differs from manifest)"
                          size="small"
                          color="warning"
                          variant="outlined"
                        />
                      </Box>
                    )}
                  </Box>
                </Box>

                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Namespace
                  </Typography>
                  <Chip
                    label={plugin.namespace}
                    size="small"
                    variant="outlined"
                    color={plugin.namespace === 'global' ? 'default' : 'secondary'}
                  />
                </Box>
              </CardContent>
            </Card>
          </Grid>

          {/* Technical Details */}
          <Grid item xs={12} md={6}>
            <Card>
              <CardContent>
                <Typography variant="h6" gutterBottom>
                  Technical Details
                </Typography>
                <Divider sx={{ mb: 2 }} />
                
                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Command
                  </Typography>
                  <Typography variant="body1" sx={{ 
                    fontFamily: 'monospace', 
                    fontSize: '0.875rem',
                    wordBreak: 'break-all',
                    backgroundColor: 'grey.50',
                    p: 1,
                    borderRadius: 1
                  }}>
                    {plugin.command}
                  </Typography>
                </Box>

                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Version
                  </Typography>
                  <Box display="flex" alignItems="center" gap={1} flexWrap="wrap">
                    <Typography variant="body1">
                      {plugin.version ? `v${plugin.version}` : 'Unknown'}
                    </Typography>
                    {plugin.marketplace && (
                      <Chip label={`Marketplace: ${plugin.marketplace.marketplaceId}`} size="small" variant="outlined" />
                    )}
                    {plugin.marketplace && canUpgrade && (
                      <Button size="small" onClick={() => setUpgradeOpen(true)}>
                        {plugin.marketplace.updateAvailable ? 'Upgrade' : 'Change version'}
                      </Button>
                    )}
                  </Box>
                </Box>

                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Created At
                  </Typography>
                  <Typography variant="body1">
                    {formatTimestamp(plugin.createdAt)}
                  </Typography>
                </Box>

                <Box mb={2}>
                  <Typography variant="body2" color="textSecondary">
                    Updated At
                  </Typography>
                  <Typography variant="body1">
                    {formatTimestamp(plugin.updatedAt)}
                  </Typography>
                </Box>
              </CardContent>
            </Card>
          </Grid>

          {/* Configuration */}
          <Grid item xs={12}>
            <Card>
              <CardContent>
                <Typography variant="h6" gutterBottom>
                  Configuration
                </Typography>
                <Divider sx={{ mb: 2 }} />
                {renderConfiguration(plugin.config)}
              </CardContent>
            </Card>
          </Grid>

          {/* LLM Associations */}
          <Grid item xs={12}>
            <Card>
              <CardContent>
                <Typography variant="h6" gutterBottom>
                  Associated Model Providers
                </Typography>
                <Divider sx={{ mb: 2 }} />
                {renderLLMAssociations(plugin.llms)}
              </CardContent>
            </Card>
          </Grid>

          {/* Agent Associations (only for agent plugins) */}
          {isAgentPlugin(plugin) && canReadAgents && (
            <Grid item xs={12}>
              <Card>
                <CardContent>
                  <Typography variant="h6" gutterBottom>
                    Managed Agents
                  </Typography>
                  <Divider sx={{ mb: 2 }} />
                  {renderAgentAssociations()}
                </CardContent>
              </Card>
            </Grid>
          )}

          {/* Auth plugins for the plugin's own /plugins/{slug}/ endpoints */}
          {getAllHookTypes(plugin).includes('custom_endpoint') && (
            <Grid item xs={12}>
              <AuthPluginsSection
                endpointPath="plugins"
                endpointId={plugin.id}
                noun="plugin's endpoints (those that require auth)"
                writePermission={P.PLUGINS_WRITE}
              />
            </Grid>
          )}

          {isEnterprise && getAllHookTypes(plugin).includes('custom_endpoint') && (
            <Grid item xs={12}>
              <EndpointTokenAuthSummary resource="plugins" id={plugin.id} permission={P.PLUGINS_WRITE} />
            </Grid>
          )}

          {/* Scheduled Tasks */}
          <Grid item xs={12}>
            <Card>
              <CardContent>
                <Typography variant="h6" gutterBottom>
                  Scheduled Tasks
                </Typography>
                <Divider sx={{ mb: 2 }} />
                <PluginSchedules pluginId={plugin.id} pluginIsActive={plugin.isActive} />
              </CardContent>
            </Card>
          </Grid>
        </Grid>

        <Box
          mt={4}
          display="flex"
          justifyContent="flex-end"
          alignItems="center"
          gap={2}
        >
          <PrimaryButton
            variant="contained"
            startIcon={<EditIcon />}
            onClick={handleEdit}
          >
            Edit
          </PrimaryButton>
          <DangerButton
            startIcon={<DeleteIcon />}
            onClick={handleDelete}
          >
            Delete
          </DangerButton>
        </Box>
      </Box>

      <PluginUpgradeDialog
        open={upgradeOpen}
        plugin={plugin}
        onClose={() => setUpgradeOpen(false)}
        onUpgraded={handleUpgraded}
      />
    </Box>
  );
};

export default PluginDetail;