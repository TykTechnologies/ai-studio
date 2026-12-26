import React, { useState, useEffect, useRef } from 'react';
import { useNavigate, useParams, Link as RouterLink } from 'react-router-dom';
import {
  Box,
  Typography,
  CircularProgress,
  Alert,
  Card,
  CardContent,
  Chip,
  Grid,
  Divider,
  List,
  ListItem,
  ListItemText,
  TextField,
  Paper,
  Collapse,
  IconButton,
} from '@mui/material';
import {
  Edit as EditIcon,
  Delete as DeleteIcon,
  Send as SendIcon,
  ExpandMore as ExpandMoreIcon,
  ExpandLess as ExpandLessIcon,
  SmartToy as SmartToyIcon,
} from '@mui/icons-material';
import {
  TitleBox,
  ContentBox,
  PrimaryButton,
  SecondaryOutlineButton,
  DangerButton,
} from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import agentService from '../../services/agentService';
import Can from '../rbac/Can';
import { P } from '../../rbac/permissions';
import { withBase } from '../../../runtimeConfig';
import NotFound from '../../pages/NotFound';

const formatDate = (value) => {
  const date = value ? new Date(value) : null;
  return date && !Number.isNaN(date.getTime()) ? date.toLocaleString() : '–';
};

const AgentDetail = () => {
  const navigate = useNavigate();
  const { id } = useParams();
  const [agent, setAgent] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false);
  const [deleteError, setDeleteError] = useState('');
  // An agent in another Workspace (or deleted) answers 404: the page shows
  // the standard not-found panel.
  const [notFound, setNotFound] = useState(false);

  // Test interface state
  const [testExpanded, setTestExpanded] = useState(false);
  const [testMessage, setTestMessage] = useState('');
  const [testMessages, setTestMessages] = useState([]);
  const [testLoading, setTestLoading] = useState(false);
  const [testSessionId, setTestSessionId] = useState('');
  const [testConnected, setTestConnected] = useState(false);
  const testMessagesEndRef = useRef(null);
  const eventSourceRef = useRef(null);

  useEffect(() => {
    loadAgent();
  }, [id]);

  useEffect(() => {
    scrollToBottom();
  }, [testMessages]);

  // Establish SSE connection when test interface is expanded
  useEffect(() => {
    if (testExpanded && agent?.isActive && !eventSourceRef.current) {
      establishTestConnection();
    } else if (!testExpanded && eventSourceRef.current) {
      // Clean up connection when collapsed
      eventSourceRef.current.close();
      eventSourceRef.current = null;
      setTestConnected(false);
      setTestSessionId('');
    }
    
    return () => {
      if (eventSourceRef.current) {
        eventSourceRef.current.close();
        eventSourceRef.current = null;
      }
    };
  }, [testExpanded, agent]);

  const scrollToBottom = () => {
    testMessagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  };

  const establishTestConnection = async () => {
    try {
      const baseURL = withBase('/api/v1');
      
      // Create SSE connection to establish session
      // Admin uses cookie auth, no need for token in URL
      const eventSource = new EventSource(`${baseURL}/agents/${id}/stream`);
      eventSourceRef.current = eventSource;
      
      eventSource.addEventListener('session', (event) => {
        const data = JSON.parse(event.data);
        setTestSessionId(data.session_id);
        setTestConnected(true);
        console.log('Test session established:', data.session_id);
        
        // Add system message
        setTestMessages(prev => [...prev, {
          type: 'system',
          content: `Connected to the managed agent. Session ID: ${data.session_id}`,
        }]);
      });
      
      // Handle agent responses
      eventSource.addEventListener('content', (event) => {
        const data = JSON.parse(event.data);
        setTestMessages(prev => {
          const newMessages = [...prev];
          const lastMsg = newMessages[newMessages.length - 1];
          
          if (lastMsg && lastMsg.type === 'agent' && !lastMsg.is_final) {
            lastMsg.content += data.content || '';
            lastMsg.is_final = data.is_final;
            return newMessages;
          }
          
          return [...newMessages, {
            type: 'agent',
            content: data.content || '',
            metadata: data.metadata,
            is_final: data.is_final,
          }];
        });
        
        setTestLoading(false);
      });
      
      eventSource.addEventListener('done', (event) => {
        setTestLoading(false);
      });
      
      // Two kinds of event arrive here: an error the server sent, which has
      // data, and a lost connection, which has none.
      eventSource.addEventListener('error', (event) => {
        setTestLoading(false);
        if (event.data) {
          const data = JSON.parse(event.data);
          setTestMessages(prev => [...prev, {
            type: 'error',
            content: data.content || 'Unknown error',
          }]);
          return;
        }
        setTestConnected(false);
        setTestSessionId('');
        setTestMessages(prev => [...prev, {
          type: 'error',
          content: 'Connection lost. Please refresh and try again.',
        }]);
      });

    } catch (err) {
      console.error('Error establishing test connection:', err);
      setTestMessages(prev => [...prev, {
        type: 'error',
        content: `Failed to connect: ${err.message}`,
      }]);
    }
  };

  const loadAgent = async () => {
    try {
      setLoading(true);
      const data = await agentService.getAgent(id);
      setAgent(data);
    } catch (err) {
      console.error('Error loading agent:', err);
      if (err.status === 404) {
        setNotFound(true);
        return;
      }
      setError(err.message);
    } finally {
      setLoading(false);
    }
  };

  const handleEdit = () => {
    navigate(`/admin/agents/edit/${id}`);
  };

  const openDeleteDialog = () => {
    setDeleteError('');
    setDeleteDialogOpen(true);
  };

  const handleDelete = async () => {
    setDeleteError('');
    try {
      await agentService.deleteAgent(id);
      navigate('/admin/agents');
    } catch (err) {
      // Shown in the dialog, which covers the page.
      setDeleteError(err.message);
    }
  };

  const handleToggleActive = async () => {
    try {
      if (agent.isActive) {
        await agentService.deactivateAgent(id);
      } else {
        await agentService.activateAgent(id);
      }
      loadAgent();
    } catch (err) {
      setError(err.message);
    }
  };

  const handleSendTestMessage = async () => {
    if (!testMessage.trim()) return;
    
    if (!testConnected || !testSessionId) {
      setTestMessages(prev => [...prev, {
        type: 'error',
        content: 'Not connected to the managed agent. Please wait for connection to establish.',
      }]);
      return;
    }

    const userMessage = testMessage;
    setTestMessage('');
    setTestLoading(true);

    // Add user message
    setTestMessages(prev => [...prev, {
      type: 'user',
      content: userMessage,
    }]);

    try {
      await agentService.sendMessage(id, testSessionId, userMessage);

      // Response will come through the SSE connection, not here
      // The content/done/error events will update the messages
      
    } catch (err) {
      console.error('Error sending test message:', err);
      setTestMessages(prev => [...prev, {
        type: 'error',
        content: err.message,
      }]);
      setTestLoading(false);
    }
  };

  const handleTestChunk = (chunk) => {
    // Handle different chunk types
    setTestMessages(prev => {
      const newMessages = [...prev];

      // If last message is same type and not complete, append to it
      const lastMsg = newMessages[newMessages.length - 1];
      if (lastMsg && lastMsg.type === chunk.type && !lastMsg.is_final) {
        lastMsg.content += chunk.content;
        lastMsg.is_final = chunk.is_final;
        return newMessages;
      }

      // Otherwise add new message
      return [...newMessages, {
        type: chunk.type,
        content: chunk.content,
        metadata: chunk.metadata,
        is_final: chunk.is_final,
      }];
    });
  };

  if (notFound) return <NotFound />;

  if (loading) {
    return (
      <Box sx={{ display: 'flex', justifyContent: 'center', mt: 4 }}>
        <CircularProgress />
      </Box>
    );
  }

  if (!agent) {
    return (
      <ContentBox>
        <Alert severity="error">Managed agent not found</Alert>
      </ContentBox>
    );
  }

  return (
    <>
      <TitleBox>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 2 }}>
          <SmartToyIcon fontSize="large" color="primary" />
          <Typography variant="headingXLarge">{agent.name}</Typography>
          <Chip
            label={agent.isActive ? 'Active' : 'Inactive'}
            color={agent.isActive ? 'success' : 'default'}
          />
        </Box>
        <Box sx={{ display: 'flex', gap: 2 }}>
          {/* Every action is checked in the agent's Workspace (Workspaces E4). */}
          <Can permission={P.AGENTS_WRITE} workspaceId={agent.workspaceId}>
            <SecondaryOutlineButton
              startIcon={<EditIcon />}
              onClick={handleEdit}
            >
              Edit
            </SecondaryOutlineButton>
          </Can>
          <Can permission={P.AGENTS_PUBLISH} workspaceId={agent.workspaceId}>
            <SecondaryOutlineButton onClick={handleToggleActive}>
              {agent.isActive ? 'Deactivate' : 'Activate'}
            </SecondaryOutlineButton>
          </Can>
          <Can permission={P.AGENTS_DELETE} workspaceId={agent.workspaceId}>
            <DangerButton
              startIcon={<DeleteIcon />}
              onClick={openDeleteDialog}
            >
              Delete
            </DangerButton>
          </Can>
        </Box>
      </TitleBox>

      <ContentBox>
        {error && (
          <Alert severity="error" sx={{ mb: 3 }}>
            {error}
          </Alert>
        )}

        <Grid container spacing={3}>
          {/* Overview */}
          <Grid item xs={12} md={6}>
            <Card>
              <CardContent>
                <Typography variant="headingMedium" gutterBottom>
                  Overview
                </Typography>
                <Divider sx={{ my: 2 }} />
                <Box>
                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary">
                      Description
                    </Typography>
                    <Typography variant="body1">
                      {agent.description || 'No description provided'}
                    </Typography>
                  </Box>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary">
                      Slug
                    </Typography>
                    <Typography variant="body1">{agent.slug}</Typography>
                  </Box>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary">
                      Created
                    </Typography>
                    <Typography variant="body1">
                      {formatDate(agent.createdAt)}
                    </Typography>
                  </Box>
                </Box>
              </CardContent>
            </Card>
          </Grid>

          {/* Configuration */}
          <Grid item xs={12} md={6}>
            <Card>
              <CardContent>
                <Typography variant="headingMedium" gutterBottom>
                  Configuration
                </Typography>
                <Divider sx={{ my: 2 }} />
                <Box>
                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary">
                      Plugin
                    </Typography>
                    <Typography
                      variant="body1"
                      component={RouterLink}
                      to={`/admin/plugins/${agent.plugin?.id}`}
                      sx={{ textDecoration: 'none', color: 'primary.main', '&:hover': { textDecoration: 'underline' } }}
                    >
                      {agent.plugin?.name || 'Unknown Plugin'}
                    </Typography>
                  </Box>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary">
                      App
                    </Typography>
                    {agent.appHidden ? (
                      // In a Workspace the caller cannot see: no name, no link.
                      <Typography variant="body1" color="text.secondary" data-testid="agent-app-hidden">
                        App in another Workspace
                      </Typography>
                    ) : (
                      <Typography
                        variant="body1"
                        component={RouterLink}
                        to={`/admin/apps/${agent.app?.id}`}
                        sx={{ textDecoration: 'none', color: 'primary.main', '&:hover': { textDecoration: 'underline' } }}
                      >
                        {agent.app?.name || 'Unknown App'}
                      </Typography>
                    )}
                  </Box>

                  <Box mb={2}>
                    <Typography variant="body2" color="textSecondary" gutterBottom>
                      Plugin Config
                    </Typography>
                    <Paper
                      sx={{
                        p: 1,
                        bgcolor: 'background.default',
                        fontFamily: 'monospace',
                        fontSize: '0.75rem',
                        maxHeight: 200,
                        overflow: 'auto',
                      }}
                    >
                      <pre style={{ margin: 0 }}>
                        {JSON.stringify(agent.config, null, 2)}
                      </pre>
                    </Paper>
                  </Box>
                </Box>
              </CardContent>
            </Card>
          </Grid>

          {/* Resources from App (not for an App in another Workspace) */}
          {!agent.appHidden && (
            <Grid item xs={12}>
              <Card>
                <CardContent>
                  <Typography variant="headingMedium" gutterBottom>
                    Available Resources (from App)
                  </Typography>
                  <Divider sx={{ my: 2 }} />
                  <Grid container spacing={2}>
                    <Grid item xs={12} md={4}>
                      <Typography variant="bodyMedium" gutterBottom>
                        Model providers ({agent.app?.llms?.length || 0})
                      </Typography>
                      <List dense>
                        {agent.app?.llms?.map((llm) => (
                          <ListItem key={llm.id}>
                            <ListItemText
                              primary={llm.name}
                              secondary={llm.vendor}
                            />
                          </ListItem>
                        ))}
                      </List>
                    </Grid>
                    <Grid item xs={12} md={4}>
                      <Typography variant="bodyMedium" gutterBottom>
                        Tools ({agent.app?.tools?.length || 0})
                      </Typography>
                      <List dense>
                        {agent.app?.tools?.map((tool) => (
                          <ListItem key={tool.id}>
                            <ListItemText primary={tool.name} />
                          </ListItem>
                        ))}
                      </List>
                    </Grid>
                    <Grid item xs={12} md={4}>
                      <Typography variant="bodyMedium" gutterBottom>
                        Datasources ({agent.app?.datasources?.length || 0})
                      </Typography>
                      <List dense>
                        {agent.app?.datasources?.map((ds) => (
                          <ListItem key={ds.id}>
                            <ListItemText primary={ds.name} />
                          </ListItem>
                        ))}
                      </List>
                    </Grid>
                  </Grid>
                </CardContent>
              </Card>
            </Grid>
          )}

          {/* Access Control */}
          <Grid item xs={12}>
            <Card>
              <CardContent>
                <Typography variant="headingMedium" gutterBottom>
                  Access Control
                </Typography>
                <Divider sx={{ my: 2 }} />
                <Box>
                  <Typography variant="bodySmallDefault" color="text.secondary" gutterBottom>
                    Groups
                  </Typography>
                  {agent.groups.length === 0 ? (
                    <Chip label="Public (All Users)" />
                  ) : (
                    <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap' }}>
                      {agent.groups.map((group) => (
                        <Chip key={group.id} label={group.name} />
                      ))}
                    </Box>
                  )}
                </Box>
              </CardContent>
            </Card>
          </Grid>

          {/* Test Interface: runs the agent, agents:execute in its Workspace. */}
          <Can permission={P.AGENTS_EXECUTE} workspaceId={agent.workspaceId}>
            <Grid item xs={12}>
              <Card>
                <CardContent>
                  <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <Typography variant="headingMedium">
                      Test Interface
                    </Typography>
                    <IconButton onClick={() => setTestExpanded(!testExpanded)}>
                      {testExpanded ? <ExpandLessIcon /> : <ExpandMoreIcon />}
                    </IconButton>
                  </Box>

                  <Collapse in={testExpanded}>
                    <Divider sx={{ my: 2 }} />

                    {/* Messages */}
                    <Paper
                      sx={{
                        p: 2,
                        mb: 2,
                        maxHeight: 400,
                        overflow: 'auto',
                        bgcolor: 'background.default',
                      }}
                    >
                      {testMessages.length === 0 ? (
                        <Typography variant="bodySmallDefault" color="text.secondary">
                          Send a message to test the managed agent
                        </Typography>
                      ) : (
                        testMessages.map((msg, idx) => (
                          <Box
                            key={idx}
                            sx={{
                              mb: 2,
                              p: 1,
                              borderRadius: 1,
                              bgcolor: msg.type === 'user' ? 'primary.light' : 'background.paper',
                            }}
                          >
                            <Typography variant="bodySmallDefault" color="text.secondary">
                              {msg.type.toUpperCase()}
                            </Typography>
                            <Typography variant="bodyMedium" sx={{ whiteSpace: 'pre-wrap' }}>
                              {msg.content}
                            </Typography>
                          </Box>
                        ))
                      )}
                      <div ref={testMessagesEndRef} />
                    </Paper>

                    {/* Input */}
                    <Box sx={{ display: 'flex', gap: 2 }}>
                      <TextField
                        fullWidth
                        placeholder="Type a message..."
                        value={testMessage}
                        onChange={(e) => setTestMessage(e.target.value)}
                        onKeyPress={(e) => {
                          if (e.key === 'Enter' && !e.shiftKey) {
                            e.preventDefault();
                            handleSendTestMessage();
                          }
                        }}
                        disabled={testLoading || !agent.isActive}
                      />
                      <PrimaryButton
                        startIcon={<SendIcon />}
                        onClick={handleSendTestMessage}
                        disabled={testLoading || !agent.isActive || !testMessage.trim()}
                      >
                        Send
                      </PrimaryButton>
                    </Box>
                  </Collapse>
                </CardContent>
              </Card>
            </Grid>
          </Can>
        </Grid>
      </ContentBox>

      <ConfirmationDialog
        open={deleteDialogOpen}
        title="Delete Managed Agent"
        message={
          <>
            {`Are you sure you want to delete the managed agent "${agent.name}"? This action cannot be undone.`}
            {deleteError && (
              <Alert severity="error" sx={{ mt: 2 }}>
                {deleteError}
              </Alert>
            )}
          </>
        }
        buttonLabel="Delete"
        primaryButtonComponent="danger"
        onConfirm={handleDelete}
        onCancel={() => setDeleteDialogOpen(false)}
      />
    </>
  );
};

export default AgentDetail;
