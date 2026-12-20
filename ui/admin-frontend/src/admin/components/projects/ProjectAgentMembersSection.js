import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Alert,
  Box,
  Chip,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  MenuItem,
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from '@mui/material';
import AddIcon from '@mui/icons-material/Add';
import { DangerOutlineButton, PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import BudgetField from '../common/BudgetField';
import {
  addProjectAgentMember,
  listProjectAgentMembers,
  removeProjectAgentMember,
  updateProjectAgentMember,
} from '../../services/projectsService';
import { ASSURANCE_LEVELS } from '../../services/agentIdentityService';
import { isEnterpriseFeature } from '../../utils/apiErrors';

const STATUS_LABELS = {
  active: 'Active',
  suspended: 'Suspended',
  pending: 'Pending approval',
  removed: 'Removed',
};
const STATUS_COLORS = { active: 'success', suspended: 'warning', pending: 'info' };

// The identity assurance a call as the agent must carry (models.ValidateMinAssurance).
const ASSURANCE_LABELS = { key: 'Key', jwt: 'JWT', delegated: 'Delegated', attested: 'Attested' };
export const ASSURANCE_OPTIONS = [
  { value: '', label: 'None' },
  ...ASSURANCE_LEVELS.map((value) => ({ value, label: ASSURANCE_LABELS[value] || value })),
];

const hasAmount = (v) => v !== null && v !== undefined;
const emptyAgent = { name: '', agent_type: '', min_assurance: '', allocation: null };

/**
 * The agent members of a project (TAS-118): agent Apps the project owns,
 * each with the project's assets and an allocation under its budget.
 * Administrators, Leads and Coordinators add, suspend, reactivate and
 * remove them; allocations are for administrators and Leads only. A
 * pending agent (auto-provisioned, awaiting approval) is approved from the
 * token binding approvals; removing it rejects it. The agent's key is not
 * shown here: agents authenticate through their identity bindings. The
 * server checks every change. In the Community Edition (402) the section
 * is not shown.
 */
const ProjectAgentMembersSection = ({ projectId, canManage = false, canAllocate = false, formatAmount }) => {
  const [agents, setAgents] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const [unavailable, setUnavailable] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const [showRemoved, setShowRemoved] = useState(false);
  const [confirm, setConfirm] = useState(null); // { kind, agent }
  const [allocating, setAllocating] = useState(null); // { agent, value }
  const [adding, setAdding] = useState(null); // the new agent's fields

  const load = useCallback(async () => {
    try {
      setAgents(await listProjectAgentMembers(projectId));
      setError('');
    } catch (err) {
      if (isEnterpriseFeature(err)) setUnavailable(true);
      else setError(err.message || 'Failed to load the agent members');
    } finally {
      setLoaded(true);
    }
  }, [projectId]);

  useEffect(() => {
    load();
  }, [load]);

  const rows = useMemo(() => agents.filter((a) => showRemoved || a.status !== 'removed'), [agents, showRemoved]);
  const removedCount = agents.filter((a) => a.status === 'removed').length;

  const run = async (fn, ok) => {
    try {
      await fn();
      setMessage({ severity: 'success', text: ok });
      load();
      return true;
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The change was refused' });
      return false;
    }
  };

  const name = (a) => a.name || `Agent ${a.app_id}`;
  const amount = (v) => (formatAmount ? formatAmount(v) : String(v));

  const doConfirmed = async () => {
    const { kind, agent } = confirm;
    setConfirm(null);
    if (kind === 'remove') {
      const ok = agent.status === 'pending' ? `${name(agent)} rejected` : `${name(agent)} removed`;
      await run(() => removeProjectAgentMember(projectId, agent.app_id), ok);
    }
    if (kind === 'suspend')
      await run(() => updateProjectAgentMember(projectId, agent.app_id, { status: 'suspended' }), `${name(agent)} suspended`);
  };

  const saveAllocation = async () => {
    const { agent, value } = allocating;
    setAllocating(null);
    const change = hasAmount(value) ? { allocation: Number(value) } : { use_default: true };
    await run(() => updateProjectAgentMember(projectId, agent.app_id, change), `Allocation of ${name(agent)} saved`);
  };

  const saveNew = async () => {
    const agent = { ...adding, name: adding.name.trim(), agent_type: adding.agent_type.trim() };
    if (!canAllocate || !hasAmount(agent.allocation)) delete agent.allocation;
    else agent.allocation = Number(agent.allocation);
    if (await run(() => addProjectAgentMember(projectId, agent), `${agent.name} added`)) setAdding(null);
  };

  if (!loaded || unavailable) return null;

  return (
    <Box data-testid="project-agent-members" sx={{ mt: 4 }}>
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 2 }}>
        <Typography variant="headingSmall">Agents</Typography>
        {canManage && (
          <PrimaryButton
            variant="contained"
            startIcon={<AddIcon />}
            onClick={() => setAdding({ ...emptyAgent })}
            data-testid="agent-member-add"
          >
            Add agent
          </PrimaryButton>
        )}
      </Box>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="agent-members-message">
          {message.text}
        </Alert>
      )}
      {removedCount > 0 && (
        <FormControlLabel
          sx={{ mb: 1 }}
          control={<Switch checked={showRemoved} onChange={(e) => setShowRemoved(e.target.checked)} />}
          label={`Show removed agents (${removedCount})`}
        />
      )}
      {rows.length === 0 ? (
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued" component="p" data-testid="agent-members-empty">
          No agents in this project yet.
        </Typography>
      ) : (
        <Box sx={{ overflowX: 'auto' }}>
          <Table size="small" data-testid="agent-members-table">
            <TableHead>
              <TableRow>
                <TableCell>Agent</TableCell>
                <TableCell>Type</TableCell>
                <TableCell>Status</TableCell>
                <TableCell align="right">Allocation</TableCell>
                <TableCell>Added</TableCell>
                {canManage && <TableCell align="right">Actions</TableCell>}
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((a) => {
                const removed = a.status === 'removed';
                const pending = a.status === 'pending';
                return (
                  <TableRow key={a.app_id} data-testid={`agent-member-${a.app_id}`}>
                    <TableCell>
                      <div>{name(a)}</div>
                      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                        App {a.app_id}
                      </Typography>
                    </TableCell>
                    <TableCell>{a.agent_type || '—'}</TableCell>
                    <TableCell>
                      <Chip
                        size="small"
                        variant="outlined"
                        color={STATUS_COLORS[a.status] || 'default'}
                        label={STATUS_LABELS[a.status] || a.status}
                        data-testid={`agent-member-status-${a.app_id}`}
                      />
                    </TableCell>
                    <TableCell align="right" data-testid={`agent-member-allocation-${a.app_id}`}>
                      {hasAmount(a.effective_allocation) ? amount(a.effective_allocation) : 'No limit'}
                      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                        {a.on_default ? 'project default' : 'own allocation'}
                      </Typography>
                    </TableCell>
                    <TableCell>{a.joined_at ? new Date(a.joined_at).toLocaleDateString() : '—'}</TableCell>
                    {canManage && (
                      <TableCell align="right">
                        {!removed && (
                          <Box sx={{ display: 'flex', gap: 1, justifyContent: 'flex-end', flexWrap: 'wrap' }}>
                            {canAllocate && !pending && (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() => setAllocating({ agent: a, value: a.on_default ? null : a.allocation })}
                                data-testid={`agent-member-allocate-${a.app_id}`}
                              >
                                Allocation
                              </SecondaryOutlineButton>
                            )}
                            {a.status === 'active' && (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() => setConfirm({ kind: 'suspend', agent: a })}
                                data-testid={`agent-member-suspend-${a.app_id}`}
                              >
                                Suspend
                              </SecondaryOutlineButton>
                            )}
                            {a.status === 'suspended' && (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() =>
                                  run(
                                    () => updateProjectAgentMember(projectId, a.app_id, { status: 'active' }),
                                    `${name(a)} reactivated`
                                  )
                                }
                                data-testid={`agent-member-reactivate-${a.app_id}`}
                              >
                                Reactivate
                              </SecondaryOutlineButton>
                            )}
                            <DangerOutlineButton
                              size="small"
                              onClick={() => setConfirm({ kind: 'remove', agent: a })}
                              data-testid={`agent-member-remove-${a.app_id}`}
                            >
                              {pending ? 'Reject' : 'Remove'}
                            </DangerOutlineButton>
                          </Box>
                        )}
                      </TableCell>
                    )}
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </Box>
      )}

      <ConfirmationDialog
        open={Boolean(confirm)}
        title={
          confirm?.kind === 'suspend' ? 'Suspend agent' : confirm?.agent?.status === 'pending' ? 'Reject agent' : 'Remove agent'
        }
        message={
          confirm?.kind === 'suspend'
            ? `Suspend ${confirm ? name(confirm.agent) : ''}? Calls as the agent are refused until it is reactivated.`
            : confirm?.agent?.status === 'pending'
            ? `Reject ${confirm ? name(confirm.agent) : ''}? Its App is revoked and its client is refused from now on.`
            : `Remove ${confirm ? name(confirm.agent) : ''} from the project? Its agent App is revoked for good; its history stays.`
        }
        buttonLabel={confirm?.kind === 'suspend' ? 'Suspend' : confirm?.agent?.status === 'pending' ? 'Reject' : 'Remove'}
        onConfirm={doConfirmed}
        onCancel={() => setConfirm(null)}
      />

      <Dialog open={Boolean(allocating)} onClose={() => setAllocating(null)} maxWidth="sm" fullWidth data-testid="agent-member-allocation-dialog">
        <DialogTitle>Allocation of {allocating ? name(allocating.agent) : ''}</DialogTitle>
        <DialogContent>
          <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
            The agent&apos;s spending limit in each budget period of the project.
          </Typography>
          {allocating && (
            <BudgetField
              label="Allocation"
              value={allocating.value}
              onChange={(v) => setAllocating({ ...allocating, value: v })}
              emptyLabel="Project default"
              emptyHelp="The agent follows the project's default allocation."
              testIdPrefix="agent-member-allocation"
            />
          )}
        </DialogContent>
        <DialogActions>
          <SecondaryOutlineButton onClick={() => setAllocating(null)}>Cancel</SecondaryOutlineButton>
          <PrimaryButton variant="contained" onClick={saveAllocation} data-testid="agent-member-allocation-save">
            Save
          </PrimaryButton>
        </DialogActions>
      </Dialog>

      <Dialog open={Boolean(adding)} onClose={() => setAdding(null)} maxWidth="sm" fullWidth data-testid="agent-member-add-dialog">
        <DialogTitle>Add an agent</DialogTitle>
        {adding && (
          <DialogContent>
            <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
              The agent gets its own App, owned by the project, with the project&apos;s assets and an allocation under its
              budget. It authenticates through identity bindings, added on the agent&apos;s page.
            </Typography>
            <TextField
              fullWidth
              required
              label="Name"
              value={adding.name}
              onChange={(e) => setAdding({ ...adding, name: e.target.value })}
              inputProps={{ 'data-testid': 'agent-member-name' }}
              sx={{ mb: 2 }}
            />
            <TextField
              fullWidth
              label="Agent type"
              helperText='A label for the kind of agent, such as "coding" or "support".'
              value={adding.agent_type}
              onChange={(e) => setAdding({ ...adding, agent_type: e.target.value })}
              inputProps={{ 'data-testid': 'agent-member-type' }}
              sx={{ mb: 2 }}
            />
            <TextField
              select
              fullWidth
              label="Minimum assurance"
              helperText="The least identity assurance a call as the agent must carry."
              value={adding.min_assurance}
              onChange={(e) => setAdding({ ...adding, min_assurance: e.target.value })}
              SelectProps={{ SelectDisplayProps: { 'data-testid': 'agent-member-assurance' } }}
              sx={{ mb: 2 }}
            >
              {ASSURANCE_OPTIONS.map((o) => (
                <MenuItem key={o.value || 'none'} value={o.value}>
                  {o.label}
                </MenuItem>
              ))}
            </TextField>
            {canAllocate ? (
              <BudgetField
                label="Allocation"
                value={adding.allocation}
                onChange={(v) => setAdding({ ...adding, allocation: v })}
                emptyLabel="Project default"
                emptyHelp="The agent follows the project's default allocation."
                testIdPrefix="agent-member-new-allocation"
              />
            ) : (
              <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="p">
                The agent follows the project&apos;s default allocation. Administrators and Project Leads can change it.
              </Typography>
            )}
          </DialogContent>
        )}
        <DialogActions>
          <SecondaryOutlineButton onClick={() => setAdding(null)}>Cancel</SecondaryOutlineButton>
          <PrimaryButton
            variant="contained"
            onClick={saveNew}
            disabled={!adding || !adding.name.trim()}
            data-testid="agent-member-add-save"
          >
            Add
          </PrimaryButton>
        </DialogActions>
      </Dialog>
    </Box>
  );
};

export default ProjectAgentMembersSection;
