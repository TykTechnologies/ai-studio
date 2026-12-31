import React, { useCallback, useEffect, useState } from 'react';
import {
  Alert,
  Box,
  Chip,
  Divider,
  FormControl,
  FormHelperText,
  Grid,
  InputLabel,
  MenuItem,
  Select,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Typography,
} from '@mui/material';
import { PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import BudgetField from '../common/BudgetField';
import BudgetAlertThresholds, { formatThresholds, useBudgetAlerts } from '../common/BudgetAlertThresholds';
import SessionCaps, { useSessionCaps } from '../common/SessionCaps';
import { getProjectBudget, resetProjectBudget, updateProject } from '../../services/projectsService';
import { MixedCurrencyNote, StatTile, TileRow } from './governance/GovernanceParts';
import {
  allocationState,
  formatCeiling,
  formatPercent,
  formatPeriodAmount,
  formatPeriodDates,
  formatSpend,
} from './governance/governanceFormat';

const hasAmount = (v) => v !== null && v !== undefined;

const highlight = { over: 'rgba(211, 47, 47, 0.08)', near: 'rgba(237, 108, 2, 0.08)' };

/** The form's starting values from a report. */
const formOf = (r) => ({
  monthly_budget: hasAmount(r?.monthly_budget) ? r.monthly_budget : null,
  budget_period: r?.budget_period || '',
  enforcement: r?.enforcement || 'alert_only',
  default_member_allocation: hasAmount(r?.default_member_allocation) ? r.default_member_allocation : null,
});

/**
 * The PATCH attributes for the fields that changed. A Lead (canEditBudget
 * false) sends only the default allocation: the server refuses anything
 * else from them (403 project_role_limit).
 */
export const budgetChanges = (before, after, canEditBudget) => {
  const out = {};
  if (canEditBudget) {
    if (after.monthly_budget !== before.monthly_budget) {
      if (hasAmount(after.monthly_budget)) out.monthly_budget = Number(after.monthly_budget);
      else out.clear_monthly_budget = true;
    }
    if (after.budget_period !== before.budget_period) out.budget_period = after.budget_period || '';
    if (after.enforcement !== before.enforcement) out.enforcement = after.enforcement;
  }
  if (after.default_member_allocation !== before.default_member_allocation) {
    if (hasAmount(after.default_member_allocation)) out.default_member_allocation = Number(after.default_member_allocation);
    else out.clear_default_member_allocation = true;
  }
  return out;
};

/**
 * The project's Budget tab (DESIGN sections 8 and 12): this period's spend
 * against the ceiling, the members' allocations, the flags (blocking,
 * over_budget, over_allocated), the budget settings and one row per member.
 * Administrators change the ceiling, period and enforcement and reset the
 * period; Leads change the default allocation; Coordinators read.
 */
const ProjectBudgetTab = ({ projectId, canEditBudget = false, canAllocate = false, onChanged }) => {
  const [report, setReport] = useState(null);
  const [form, setForm] = useState(formOf(null));
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const [saving, setSaving] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);
  const alerts = useBudgetAlerts(`/projects/${projectId}`);
  const caps = useSessionCaps(`/projects/${projectId}`);

  const show = (r) => {
    setReport(r);
    setForm(formOf(r));
  };

  const load = useCallback(async () => {
    try {
      show(await getProjectBudget(projectId));
      setError('');
    } catch (err) {
      setError(err.message || 'Failed to load the budget');
    }
  }, [projectId]);

  useEffect(() => {
    load();
  }, [load]);

  if (error) {
    return (
      <Alert severity="error" data-testid="project-budget-error">
        {error}
      </Alert>
    );
  }
  if (!report) return null;

  const r = report;
  const hasCeiling = hasAmount(r.monthly_budget);
  const changes = budgetChanges(formOf(r), form, canEditBudget);
  const budgetDirty = Object.keys(changes).length > 0;
  const showAlerts = alerts.applied && hasAmount(form.monthly_budget);
  const alertsDirty = canEditBudget && showAlerts && alerts.dirty;
  const capsDirty = canEditBudget && caps.dirty;

  const save = async () => {
    setSaving(true);
    try {
      if (budgetDirty) await updateProject(projectId, changes);
      const alertsError = alertsDirty ? await alerts.save() : null;
      const capsError = capsDirty ? await caps.save() : null;
      const errors = [
        alertsError && `The alert thresholds were not saved: ${alertsError}`,
        capsError && `The session spend cap was not saved: ${capsError}`,
      ].filter(Boolean);
      setMessage(errors.length ? { severity: 'error', text: errors.join(' ') } : { severity: 'success', text: 'Budget saved' });
      await load();
      if (onChanged) onChanged();
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The change was refused' });
    } finally {
      setSaving(false);
    }
  };

  const reset = async () => {
    setConfirmReset(false);
    try {
      show(await resetProjectBudget(projectId));
      setMessage({ severity: 'success', text: 'A new budget period started now' });
      if (onChanged) onChanged();
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The reset was refused' });
    }
  };

  return (
    <Box data-testid="project-budget-tab">
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="project-budget-message">
          {message.text}
        </Alert>
      )}
      {r.blocking && (
        <Alert severity="error" sx={{ mb: 2 }} data-testid="project-budget-blocking">
          The project has reached its ceiling and blocks: requests of its members and of the Apps charged to it are refused
          until the next period{canEditBudget ? ', a reset or a higher ceiling' : ''}.
        </Alert>
      )}
      {!r.blocking && r.over_budget && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="project-budget-over">
          The project has spent its ceiling for this period. It alerts only, so requests are still served.
        </Alert>
      )}
      {r.over_allocated && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="project-budget-over-allocated">
          Members&apos; allocations add up to {formatPeriodAmount(r.allocated, r)}, {formatPeriodAmount(-r.unallocated, r)} more
          than the ceiling. This is allowed, but the ceiling may stop members before their own allocation does.
        </Alert>
      )}
      {r.mixed_currency && <MixedCurrencyNote testId="project-budget-mixed" />}

      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div" sx={{ mb: 1 }}>
        Current budget period: {formatPeriodDates(r)}
      </Typography>
      <TileRow>
        <StatTile
          label="Spent this period"
          value={r.mixed_currency ? formatSpend(r.spent_by_currency) : formatPeriodAmount(r.spent, r)}
          sub={hasCeiling ? `${formatPercent(r.usage)} of ${formatCeiling(r)}` : 'No ceiling'}
          tone={r.blocking ? 'error' : r.over_budget ? 'warning' : undefined}
          testId="budget-tile-spent"
        />
        <StatTile
          label="Ceiling"
          value={formatCeiling(r)}
          sub={r.enforcement === 'hard_block' ? 'Blocks requests' : 'Alerts only'}
          testId="budget-tile-ceiling"
        />
        <StatTile
          label="Allocated"
          value={formatPeriodAmount(r.allocated, r)}
          sub={
            hasCeiling
              ? r.over_allocated
                ? `${formatPeriodAmount(-r.unallocated, r)} over the ceiling`
                : `${formatPeriodAmount(r.unallocated, r)} unallocated`
              : undefined
          }
          tone={r.over_allocated ? 'warning' : undefined}
          testId="budget-tile-allocated"
        />
        <StatTile label="Chat" value={formatPeriodAmount(r.chat_spent, r)} sub="Part of the spend this period" testId="budget-tile-chat" />
      </TileRow>

      <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
        Budget settings
      </Typography>
      {!canAllocate && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-budget-readonly">
          Administrators change the ceiling; administrators and Project Leads change the default allocation.
        </Typography>
      )}
      {canAllocate && !canEditBudget && (
        <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-budget-lead">
          As a Project Lead you change the default allocation; administrators change the ceiling, period and enforcement.
        </Typography>
      )}
      <Grid container spacing={3}>
        <Grid item xs={12} md={8}>
          <BudgetField
            label="Project budget (ceiling)"
            value={form.monthly_budget}
            onChange={(v) => setForm({ ...form, monthly_budget: v })}
            period={form.budget_period}
            onPeriodChange={(v) => setForm({ ...form, budget_period: v })}
            disabled={!canEditBudget}
            alertOnly={form.enforcement === 'alert_only'}
            emptyLabel="No ceiling"
            emptyHelp="The project's spend is not capped; member allocations still apply."
            testIdPrefix="budget-ceiling"
          />
        </Grid>
        <Grid item xs={12} md={4}>
          <FormControl fullWidth disabled={!canEditBudget}>
            <InputLabel id="budget-enforcement-label">At the ceiling</InputLabel>
            <Select
              labelId="budget-enforcement-label"
              label="At the ceiling"
              value={form.enforcement}
              onChange={(e) => setForm({ ...form, enforcement: e.target.value })}
              data-testid="budget-enforcement"
            >
              <MenuItem value="alert_only">Alert only</MenuItem>
              <MenuItem value="hard_block">Block requests</MenuItem>
            </Select>
            <FormHelperText>Alerts go to administrators, Leads and Coordinators at {formatThresholds(alerts.stored)}.</FormHelperText>
          </FormControl>
        </Grid>
        {showAlerts && (
          <Grid item xs={12} md={8}>
            <BudgetAlertThresholds alerts={alerts} disabled={!canEditBudget} />
          </Grid>
        )}
        <Grid item xs={12} md={8}>
          <BudgetField
            label="Default member allocation"
            value={form.default_member_allocation}
            onChange={(v) => setForm({ ...form, default_member_allocation: v })}
            disabled={!canAllocate}
            emptyLabel="No limit"
            emptyHelp="Members' own spending is not capped by default."
            testIdPrefix="budget-allocation"
          />
        </Grid>
        {caps.available && (
          <Grid item xs={12} md={8}>
            <SessionCaps caps={caps} disabled={!canEditBudget} />
          </Grid>
        )}
        {canAllocate && (
          <Grid item xs={12}>
            <Box display="flex" gap={2}>
              <PrimaryButton variant="contained" onClick={save} disabled={!(budgetDirty || alertsDirty || capsDirty) || (alertsDirty && Boolean(alerts.error)) || (capsDirty && caps.invalid) || saving} data-testid="budget-save">
                Save
              </PrimaryButton>
              {canEditBudget && (
                <SecondaryOutlineButton onClick={() => setConfirmReset(true)} data-testid="budget-reset">
                  Reset period
                </SecondaryOutlineButton>
              )}
            </Box>
          </Grid>
        )}
      </Grid>

      <Divider sx={{ my: 4 }} />
      <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
        Members this period
      </Typography>
      {(r.members || []).length === 0 ? (
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          No members yet.
        </Typography>
      ) : (
        <Box sx={{ overflowX: 'auto' }}>
          <Table size="small" data-testid="budget-members-table">
            <TableHead>
              <TableRow>
                <TableCell>Member</TableCell>
                <TableCell align="right">Allocation</TableCell>
                <TableCell align="right">Spent</TableCell>
                <TableCell align="right">Used</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {r.members.map((m) => {
                const state = allocationState(m);
                return (
                  <TableRow
                    key={m.user_id}
                    // '&&' outranks the theme's striped rows.
                    sx={state ? { '&&': { bgcolor: highlight[state] } } : undefined}
                    data-testid={`budget-member-${m.user_id}`}
                    data-allocation-state={state || 'ok'}
                  >
                    <TableCell>
                      {m.name || m.email}
                      {m.status === 'suspended' && <Chip size="small" label="Suspended" sx={{ ml: 1 }} variant="outlined" />}
                    </TableCell>
                    <TableCell align="right">
                      {hasAmount(m.allocation) ? formatPeriodAmount(m.allocation, r) : 'No limit'}
                      {m.on_default && hasAmount(m.allocation) && (
                        <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                          default
                        </Typography>
                      )}
                    </TableCell>
                    <TableCell align="right">{formatPeriodAmount(m.spent, r)}</TableCell>
                    <TableCell align="right">{hasAmount(m.allocation) ? formatPercent(m.member_usage) : '—'}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </Box>
      )}

      <ConfirmationDialog
        open={confirmReset}
        title="Reset the budget period"
        message="Start a new budget period now? Spend before now no longer counts against the ceiling, and a blocked project's Apps are served again."
        buttonLabel="Reset period"
        onConfirm={reset}
        onCancel={() => setConfirmReset(false)}
      />
    </Box>
  );
};

export default ProjectBudgetTab;
