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
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Typography,
} from '@mui/material';
import { DangerOutlineButton, PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import BudgetField from '../common/BudgetField';
import ProjectAgentMembersSection from './ProjectAgentMembersSection';
import {
  getProjectBudget,
  listProjectMembers,
  removeProjectMember,
  updateProjectMember,
} from '../../services/projectsService';
import { getProjectOverview } from '../../services/projectGovernanceService';
import { defaultRange, formatDateTime, formatPeriodAmount } from './governance/governanceFormat';

const STATUS_LABELS = { active: 'Active', suspended: 'Suspended', removed: 'Removed' };

const hasAmount = (v) => v !== null && v !== undefined;

/**
 * The project's Members tab (DESIGN section 12): each member's allocation
 * (the project's default or their own), spend this period, last activity,
 * when their key was last used and their status. Administrators, Leads and
 * Coordinators suspend, reactivate and remove members; allocations are for
 * administrators and Leads only. The server checks every change. The
 * project's agents are listed below the users (ProjectAgentMembersSection).
 */
const ProjectMembersTab = ({ projectId, canManage = false, canAllocate = false }) => {
  const [members, setMembers] = useState([]);
  const [report, setReport] = useState(null);
  const [lastActive, setLastActive] = useState(new Map());
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const [showRemoved, setShowRemoved] = useState(false);
  const [confirm, setConfirm] = useState(null); // { kind, member }
  const [allocating, setAllocating] = useState(null); // { member, value }

  const load = useCallback(async () => {
    try {
      setMembers(await listProjectMembers(projectId));
      setError('');
    } catch (err) {
      setError(err.message || 'Failed to load the members');
    } finally {
      setLoaded(true);
    }
    // Spend this period and last activity are extras: the list stands without them.
    getProjectBudget(projectId)
      .then(setReport)
      .catch(() => setReport(null));
    getProjectOverview(projectId, defaultRange())
      .then((o) => setLastActive(new Map((o?.members || []).map((m) => [m.user_id, m.range?.last_active]))))
      .catch(() => setLastActive(new Map()));
  }, [projectId]);

  useEffect(() => {
    load();
  }, [load]);

  const spentBy = useMemo(() => new Map((report?.members || []).map((m) => [m.user_id, m.spent])), [report]);
  const rows = useMemo(
    () => members.filter((m) => showRemoved || m.status !== 'removed'),
    [members, showRemoved]
  );
  const removedCount = members.length - members.filter((m) => m.status !== 'removed').length;

  const run = async (fn, ok) => {
    try {
      await fn();
      setMessage({ severity: 'success', text: ok });
      load();
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The change was refused' });
    }
  };

  const name = (m) => m.name || m.email || `User ${m.user_id}`;

  const doConfirmed = async () => {
    const { kind, member } = confirm;
    setConfirm(null);
    if (kind === 'remove') await run(() => removeProjectMember(projectId, member.user_id), `${name(member)} removed`);
    if (kind === 'suspend')
      await run(() => updateProjectMember(projectId, member.user_id, { status: 'suspended' }), `${name(member)} suspended`);
  };

  const saveAllocation = async () => {
    const { member, value } = allocating;
    setAllocating(null);
    const change = hasAmount(value) ? { allocation: Number(value) } : { use_default: true };
    await run(() => updateProjectMember(projectId, member.user_id, change), `Allocation of ${name(member)} saved`);
  };

  if (!loaded) return null;

  return (
    <Box data-testid="project-members-tab">
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="project-members-message">
          {message.text}
        </Alert>
      )}
      {!canManage && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-members-readonly">
          Administrators, Leads and Coordinators of this project suspend and remove members.
        </Typography>
      )}
      {canManage && !canAllocate && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-members-no-allocation">
          Allocations are set by administrators and Project Leads.
        </Typography>
      )}
      {removedCount > 0 && (
        <FormControlLabel
          sx={{ mb: 1 }}
          control={<Switch checked={showRemoved} onChange={(e) => setShowRemoved(e.target.checked)} />}
          label={`Show removed members (${removedCount})`}
        />
      )}
      {rows.length === 0 ? (
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-members-empty">
          No members yet. Invite people from the Invites tab.
        </Typography>
      ) : (
        <Box sx={{ overflowX: 'auto' }}>
          <Table size="small" data-testid="project-members-table">
            <TableHead>
              <TableRow>
                <TableCell>Member</TableCell>
                <TableCell>Status</TableCell>
                <TableCell align="right">Allocation</TableCell>
                <TableCell align="right">Spent this period</TableCell>
                <TableCell>Last active</TableCell>
                <TableCell>Key last used</TableCell>
                <TableCell>Joined</TableCell>
                {canManage && <TableCell align="right">Actions</TableCell>}
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((m) => {
                const removed = m.status === 'removed';
                return (
                  <TableRow key={m.user_id} data-testid={`project-member-${m.user_id}`}>
                    <TableCell>
                      <div>{m.name || m.email}</div>
                      {m.name && (
                        <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                          {m.email}
                        </Typography>
                      )}
                    </TableCell>
                    <TableCell>
                      <Chip
                        size="small"
                        variant="outlined"
                        color={m.status === 'active' ? 'success' : m.status === 'suspended' ? 'warning' : 'default'}
                        label={STATUS_LABELS[m.status] || m.status}
                        data-testid={`project-member-status-${m.user_id}`}
                      />
                    </TableCell>
                    <TableCell align="right" data-testid={`project-member-allocation-${m.user_id}`}>
                      {hasAmount(m.effective_allocation) ? formatPeriodAmount(m.effective_allocation, report) : 'No limit'}
                      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                        {m.on_default ? 'project default' : 'own allocation'}
                      </Typography>
                    </TableCell>
                    <TableCell align="right">
                      {spentBy.has(m.user_id) ? formatPeriodAmount(spentBy.get(m.user_id), report) : '—'}
                    </TableCell>
                    <TableCell>{formatDateTime(lastActive.get(m.user_id))}</TableCell>
                    <TableCell>{formatDateTime(m.key_last_used_at)}</TableCell>
                    <TableCell>{m.joined_at ? new Date(m.joined_at).toLocaleDateString() : '—'}</TableCell>
                    {canManage && (
                      <TableCell align="right">
                        {!removed && (
                          <Box sx={{ display: 'flex', gap: 1, justifyContent: 'flex-end', flexWrap: 'wrap' }}>
                            {canAllocate && (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() => setAllocating({ member: m, value: m.on_default ? null : m.allocation })}
                                data-testid={`member-allocate-${m.user_id}`}
                              >
                                Allocation
                              </SecondaryOutlineButton>
                            )}
                            {m.status === 'active' ? (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() => setConfirm({ kind: 'suspend', member: m })}
                                data-testid={`member-suspend-${m.user_id}`}
                              >
                                Suspend
                              </SecondaryOutlineButton>
                            ) : (
                              <SecondaryOutlineButton
                                size="small"
                                onClick={() =>
                                  run(
                                    () => updateProjectMember(projectId, m.user_id, { status: 'active' }),
                                    `${name(m)} reactivated`
                                  )
                                }
                                data-testid={`member-reactivate-${m.user_id}`}
                              >
                                Reactivate
                              </SecondaryOutlineButton>
                            )}
                            <DangerOutlineButton
                              size="small"
                              onClick={() => setConfirm({ kind: 'remove', member: m })}
                              data-testid={`member-remove-${m.user_id}`}
                            >
                              Remove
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
        title={confirm?.kind === 'remove' ? 'Remove member' : 'Suspend member'}
        message={
          confirm?.kind === 'remove'
            ? `Remove ${confirm ? name(confirm.member) : ''} from the project? Their key stops working for it. Their spend history stays; rejoining needs a new invite.`
            : `Suspend ${confirm ? name(confirm.member) : ''}? Their key stops working for this project until they are reactivated.`
        }
        buttonLabel={confirm?.kind === 'remove' ? 'Remove' : 'Suspend'}
        onConfirm={doConfirmed}
        onCancel={() => setConfirm(null)}
      />

      <Dialog open={Boolean(allocating)} onClose={() => setAllocating(null)} maxWidth="sm" fullWidth data-testid="member-allocation-dialog">
        <DialogTitle>Allocation of {allocating ? name(allocating.member) : ''}</DialogTitle>
        <DialogContent>
          <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
            The member&apos;s spending limit in each budget period of the project.
          </Typography>
          {allocating && (
            <BudgetField
              label="Allocation"
              value={allocating.value}
              onChange={(v) => setAllocating({ ...allocating, value: v })}
              emptyLabel="Project default"
              emptyHelp="The member follows the project's default allocation."
              testIdPrefix="member-allocation"
            />
          )}
        </DialogContent>
        <DialogActions>
          <SecondaryOutlineButton onClick={() => setAllocating(null)}>Cancel</SecondaryOutlineButton>
          <PrimaryButton variant="contained" onClick={saveAllocation} data-testid="member-allocation-save">
            Save
          </PrimaryButton>
        </DialogActions>
      </Dialog>

      <ProjectAgentMembersSection
        projectId={projectId}
        canManage={canManage}
        canAllocate={canAllocate}
        formatAmount={(v) => formatPeriodAmount(v, report)}
      />
    </Box>
  );
};

export default ProjectMembersTab;
