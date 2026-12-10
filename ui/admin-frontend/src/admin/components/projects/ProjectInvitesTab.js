import React, { useCallback, useEffect, useState } from 'react';
import {
  Alert,
  Box,
  Chip,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  Grid,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from '@mui/material';
import AddIcon from '@mui/icons-material/Add';
import { DangerOutlineButton, PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import BudgetField from '../common/BudgetField';
import RelationshipPicker from '../common/relationship-picker';
import { roleCandidates } from './ProjectRolesField';
import { parseEmails } from './projectFormat';
import apiClient from '../../utils/apiClient';
import { listAll } from '../../utils/listAll';
import {
  createProjectInvite,
  listProjectInvites,
  resendProjectInvite,
  revokeProjectInvite,
} from '../../services/projectsService';
import { formatDateTime } from './governance/governanceFormat';

/** The status filters, in the order shown; '' lists every invite. */
export const INVITE_FILTERS = [
  { value: 'pending', label: 'Pending' },
  { value: 'expired', label: 'Expired' },
  { value: 'declined', label: 'Declined' },
  { value: 'revoked', label: 'Revoked' },
  { value: 'accepted', label: 'Accepted' },
  { value: '', label: 'All' },
];

const STATUS_COLORS = { pending: 'info', accepted: 'success', expired: 'warning', declined: 'default', revoked: 'default' };

const DEFAULT_EXPIRY_DAYS = 14;
const MAX_EXPIRY_DAYS = 90;

const invitee = (inv) => (inv.user_name ? `${inv.user_name}` : inv.user_email || inv.email || `User ${inv.user_id}`);

/**
 * The invite form: users with an account (when the caller may list users)
 * and email addresses, an allocation of the invitees' own (administrators
 * and Leads only; a Coordinator invites at the project's default) and the
 * expiry. Each invite is sent on its own and its result shown.
 */
const InviteDialog = ({ open, projectId, canAllocate, onClose, onSent }) => {
  const [users, setUsers] = useState([]);
  const [picked, setPicked] = useState([]);
  const [emails, setEmails] = useState('');
  const [allocation, setAllocation] = useState(null);
  const [days, setDays] = useState(DEFAULT_EXPIRY_DAYS);
  const [results, setResults] = useState([]);
  const [sending, setSending] = useState(false);

  useEffect(() => {
    if (!open) return undefined;
    let live = true;
    setPicked([]);
    setEmails('');
    setAllocation(null);
    setDays(DEFAULT_EXPIRY_DAYS);
    setResults([]);
    // Without users read (a Coordinator may lack it) only email addresses are offered.
    listAll(apiClient, '/users')
      .then((r) => live && setUsers(roleCandidates(r.data?.data)))
      .catch(() => live && setUsers([]));
    return () => {
      live = false;
    };
  }, [open]);

  const dayCount = Number(days);
  const daysValid = Number.isInteger(dayCount) && dayCount >= 1 && dayCount <= MAX_EXPIRY_DAYS;
  const targets = [
    ...picked.map((u) => ({ label: u.name, body: { user_id: Number(u.id) } })),
    ...parseEmails(emails).map((email) => ({ label: email, body: { email } })),
  ];

  const send = async () => {
    setSending(true);
    const out = [];
    let sent = 0;
    for (const t of targets) {
      const body = { ...t.body, expires_in_days: dayCount };
      if (canAllocate && allocation !== null && allocation !== undefined) body.allocation = Number(allocation);
      try {
        await createProjectInvite(projectId, body);
        out.push({ label: t.label, ok: true });
        sent += 1;
      } catch (err) {
        out.push({ label: t.label, ok: false, message: err.message || 'refused' });
      }
    }
    setResults(out);
    setSending(false);
    if (sent > 0) onSent();
    // Keep only the refused ones for another try.
    setPicked(picked.filter((u) => out.some((r) => !r.ok && r.label === u.name)));
    setEmails(
      parseEmails(emails)
        .filter((e) => out.some((r) => !r.ok && r.label === e))
        .join(', ')
    );
  };

  return (
    <Dialog open={open} onClose={onClose} maxWidth="md" fullWidth data-testid="invite-dialog">
      <DialogTitle>Invite people</DialogTitle>
      <DialogContent>
        <Grid container spacing={3} sx={{ pt: 1 }}>
          {users.length > 0 && (
            <Grid item xs={12}>
              <RelationshipPicker
                label="Users"
                itemLabel="user"
                value={picked}
                onChange={setPicked}
                options={users}
                getOptionSecondary={(u) => u.email || undefined}
              />
            </Grid>
          )}
          <Grid item xs={12}>
            <TextField
              fullWidth
              multiline
              rows={3}
              label="Email addresses"
              placeholder="one@example.com, two@example.com"
              value={emails}
              onChange={(e) => setEmails(e.target.value)}
              helperText="For people without an account yet: the invite waits until they sign in with this address."
              inputProps={{ 'data-testid': 'invite-dialog-emails' }}
            />
          </Grid>
          {canAllocate && (
            <Grid item xs={12} md={7}>
              <BudgetField
                label="Allocation"
                value={allocation}
                onChange={setAllocation}
                emptyLabel="Project default"
                emptyHelp="Each member gets the project's default allocation."
                testIdPrefix="invite-dialog-allocation"
              />
            </Grid>
          )}
          <Grid item xs={12} md={5}>
            <TextField
              fullWidth
              type="number"
              label="Expires after (days)"
              value={days}
              onChange={(e) => setDays(e.target.value)}
              error={!daysValid}
              helperText={daysValid ? 'An invite not answered by then expires.' : `1 to ${MAX_EXPIRY_DAYS} days`}
              inputProps={{ min: 1, max: MAX_EXPIRY_DAYS, 'data-testid': 'invite-dialog-days' }}
            />
          </Grid>
          {!canAllocate && (
            <Grid item xs={12}>
              <Typography variant="bodySmallDefault" color="text.defaultSubdued" data-testid="invite-dialog-default-allocation">
                Invitees get the project&apos;s default allocation; a Lead or an administrator can change it later.
              </Typography>
            </Grid>
          )}
          {results.length > 0 && (
            <Grid item xs={12} data-testid="invite-dialog-results">
              {results.map((r) => (
                <Alert key={r.label} severity={r.ok ? 'success' : 'error'} sx={{ mb: 1 }}>
                  {r.ok ? `Invited ${r.label}` : `${r.label}: ${r.message}`}
                </Alert>
              ))}
            </Grid>
          )}
        </Grid>
      </DialogContent>
      <DialogActions>
        <SecondaryOutlineButton onClick={onClose}>Close</SecondaryOutlineButton>
        <PrimaryButton
          variant="contained"
          onClick={send}
          disabled={sending || targets.length === 0 || !daysValid}
          data-testid="invite-dialog-send"
        >
          Send invites
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

/**
 * The project's Invites tab (DESIGN section 12): its invites by status, with
 * who was invited, by whom, the allocation, and when the invite expires.
 * Administrators, Leads and Coordinators send, resend and revoke invites.
 */
const ProjectInvitesTab = ({ projectId, canManage = false, canAllocate = false, archived = false }) => {
  const [status, setStatus] = useState('pending');
  const [invites, setInvites] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const [revoking, setRevoking] = useState(null);
  const [inviting, setInviting] = useState(false);

  const load = useCallback(async () => {
    try {
      setInvites(await listProjectInvites(projectId, status));
      setError('');
    } catch (err) {
      setError(err.message || 'Failed to load the invites');
    } finally {
      setLoaded(true);
    }
  }, [projectId, status]);

  useEffect(() => {
    load();
  }, [load]);

  const run = async (fn, ok) => {
    try {
      await fn();
      setMessage({ severity: 'success', text: ok });
      load();
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The change was refused' });
    }
  };

  const doRevoke = async () => {
    const inv = revoking;
    setRevoking(null);
    await run(() => revokeProjectInvite(inv.id), `Invite to ${invitee(inv)} revoked`);
  };

  return (
    <Box data-testid="project-invites-tab">
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="project-invites-message">
          {message.text}
        </Alert>
      )}
      <Box sx={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', mb: 2, gap: 2, flexWrap: 'wrap' }}>
        <ToggleButtonGroup size="small" exclusive value={status} onChange={(_, v) => v !== null && setStatus(v)}>
          {INVITE_FILTERS.map((f) => (
            <ToggleButton key={f.label} value={f.value} data-testid={`invite-filter-${f.label.toLowerCase()}`}>
              {f.label}
            </ToggleButton>
          ))}
        </ToggleButtonGroup>
        {canManage && !archived && (
          <PrimaryButton variant="contained" startIcon={<AddIcon />} onClick={() => setInviting(true)} data-testid="invite-people">
            Invite people
          </PrimaryButton>
        )}
      </Box>
      {!canManage && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-invites-readonly">
          Administrators, Leads and Coordinators of this project send and revoke invites.
        </Typography>
      )}
      {canManage && archived && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
          An archived project takes no new invites.
        </Typography>
      )}
      {loaded && invites.length === 0 ? (
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-invites-empty">
          No invites here.
        </Typography>
      ) : (
        <Box sx={{ overflowX: 'auto' }}>
          <Table size="small" data-testid="project-invites-table">
            <TableHead>
              <TableRow>
                <TableCell>Invitee</TableCell>
                <TableCell>Status</TableCell>
                <TableCell align="right">Allocation</TableCell>
                <TableCell>Invited by</TableCell>
                <TableCell>Sent</TableCell>
                <TableCell>Expires</TableCell>
                {canManage && <TableCell align="right">Actions</TableCell>}
              </TableRow>
            </TableHead>
            <TableBody>
              {invites.map((inv) => (
                <TableRow key={inv.id} data-testid={`project-invite-${inv.id}`}>
                  <TableCell>
                    <div>{invitee(inv)}</div>
                    {inv.user_name && (inv.user_email || inv.email) && (
                      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                        {inv.user_email || inv.email}
                      </Typography>
                    )}
                    {!inv.user_id && (
                      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                        no account yet
                      </Typography>
                    )}
                  </TableCell>
                  <TableCell>
                    <Chip
                      size="small"
                      variant="outlined"
                      color={STATUS_COLORS[inv.status] || 'default'}
                      label={inv.status}
                      data-testid={`project-invite-status-${inv.id}`}
                    />
                  </TableCell>
                  <TableCell align="right">
                    {inv.allocation === null || inv.allocation === undefined
                      ? 'Project default'
                      : `$${Number(inv.allocation).toFixed(2)}`}
                  </TableCell>
                  <TableCell>{inv.invited_by_name || '—'}</TableCell>
                  <TableCell>{formatDateTime(inv.created_at)}</TableCell>
                  <TableCell>{inv.status === 'pending' ? formatDateTime(inv.expires_at) : '—'}</TableCell>
                  {canManage && (
                    <TableCell align="right">
                      {inv.status === 'pending' && (
                        <Box sx={{ display: 'flex', gap: 1, justifyContent: 'flex-end' }}>
                          <SecondaryOutlineButton
                            size="small"
                            onClick={() => run(() => resendProjectInvite(inv.id), `Invite to ${invitee(inv)} sent again`)}
                            data-testid={`invite-resend-${inv.id}`}
                          >
                            Resend
                          </SecondaryOutlineButton>
                          <DangerOutlineButton size="small" onClick={() => setRevoking(inv)} data-testid={`invite-revoke-${inv.id}`}>
                            Revoke
                          </DangerOutlineButton>
                        </Box>
                      )}
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Box>
      )}

      <ConfirmationDialog
        open={Boolean(revoking)}
        title="Revoke invite"
        message={`Revoke the invite to ${revoking ? invitee(revoking) : ''}? They will no longer see it.`}
        buttonLabel="Revoke"
        onConfirm={doRevoke}
        onCancel={() => setRevoking(null)}
      />
      <InviteDialog
        open={inviting}
        projectId={projectId}
        canAllocate={canAllocate}
        onClose={() => setInviting(false)}
        onSent={load}
      />
    </Box>
  );
};

export default ProjectInvitesTab;
