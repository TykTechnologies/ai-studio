import React, { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Alert,
  Box,
  Chip,
  CircularProgress,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Tooltip,
  Typography,
} from '@mui/material';
import { getOrgOverview } from '../../../services/projectGovernanceService';
import { isEnterpriseFeature } from '../../../utils/apiErrors';
import { ExportButtons, MixedCurrencyNote, RangeBar, Sparkline, StatTile, TileRow } from './GovernanceParts';
import {
  defaultRange,
  formatCeiling,
  formatCount,
  formatPercent,
  formatPeriodAmount,
  formatSpend,
  isMixed,
} from './governanceFormat';

/** The flags of a project's current period, as chips. */
export const ProjectFlags = ({ row }) => {
  const p = row.period || {};
  const flags = [];
  if (row.archived) flags.push(['Archived', 'default']);
  if (p.blocking) flags.push(['Blocking', 'error']);
  else if (p.over_budget) flags.push(['Over budget', 'error']);
  if (p.over_allocated) flags.push(['Over-allocated', 'warning']);
  if (p.mixed_currency) flags.push(['Mixed currency', 'warning']);
  return (
    <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
      {flags.map(([label, color]) => (
        <Chip key={label} size="small" color={color} variant="outlined" label={label} />
      ))}
    </Stack>
  );
};

/**
 * The organisation overview at the top of Projects (DESIGN 13.1): spend in
 * projects against unattributed spend, projects over budget and blocking,
 * then one row per project with its current period, members, the range's
 * tokens and requests and a daily spend line; exports below.
 */
const OrgOverview = ({ wsLabel, showWorkspace }) => {
  const navigate = useNavigate();
  const [range, setRange] = useState(defaultRange);
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [hidden, setHidden] = useState(false);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let live = true;
    setLoading(true);
    getOrgOverview(range)
      .then((d) => {
        if (!live) return;
        setData(d);
        setError('');
      })
      .catch((err) => {
        if (!live) return;
        // Community Edition: the list above shows the upgrade prompt.
        if (isEnterpriseFeature(err)) setHidden(true);
        else setError(err.message || 'Failed to load the overview');
      })
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [range]);

  if (hidden) return null;

  const rows = data?.projects || [];
  const showsOrg = data && data.unattributed !== null && data.unattributed !== undefined;
  const mixed = data && (isMixed(data.in_projects) || (showsOrg && isMixed(data.total)));

  return (
    <Box sx={{ mb: 4 }} data-testid="org-overview">
      <Typography variant="headingMedium" component="h2" sx={{ mb: 2 }}>
        Overview
      </Typography>
      <RangeBar range={range} onChange={setRange}>
        {loading && <CircularProgress size={20} />}
      </RangeBar>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {data && (
        <>
          {mixed && <MixedCurrencyNote />}
          <TileRow>
            <StatTile
              label="Spend in projects"
              value={formatSpend(data.in_projects)}
              sub={showsOrg ? `of ${formatSpend(data.total)} in total` : 'Projects you can read'}
              testId="tile-in-projects"
            />
            {showsOrg && (
              <StatTile
                label="Unattributed spend"
                value={formatSpend(data.unattributed)}
                sub="Charged to no project"
                testId="tile-unattributed"
              />
            )}
            <StatTile
              label="Projects over budget"
              value={formatCount(data.over_budget)}
              sub={`Blocking requests: ${formatCount(data.blocking)}`}
              tone={data.blocking > 0 ? 'error' : data.over_budget > 0 ? 'warning' : undefined}
              testId="tile-over-budget"
            />
            {typeof data.pending_pushes === 'number' && (
              <StatTile
                label="Pending pushes"
                value={formatCount(data.pending_pushes)}
                sub="Projects with changes waiting for an edge push"
                tone={data.pending_pushes > 0 ? 'warning' : undefined}
                testId="tile-pending-pushes"
              />
            )}
          </TileRow>
          {rows.length === 0 ? (
            <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="org-overview-empty">
              No project spend to show for this range.
            </Typography>
          ) : (
            <Box sx={{ overflowX: 'auto' }}>
              <Table size="small" data-testid="org-overview-table">
                <TableHead>
                  <TableRow>
                    <TableCell>Project</TableCell>
                    <TableCell>Budget code</TableCell>
                    {showWorkspace && <TableCell>Workspace</TableCell>}
                    <TableCell align="right">Period spend</TableCell>
                    <TableCell align="right">Ceiling</TableCell>
                    <TableCell align="right">Forecast</TableCell>
                    <TableCell align="right">Allocated</TableCell>
                    <TableCell align="right">Members</TableCell>
                    <TableCell align="right">Range spend</TableCell>
                    <TableCell align="right">Tokens</TableCell>
                    <TableCell align="right">Requests</TableCell>
                    <TableCell>Last 30 days</TableCell>
                    <TableCell>Flags</TableCell>
                  </TableRow>
                </TableHead>
                <TableBody>
                  {rows.map((row) => {
                    const p = row.period || {};
                    return (
                      <TableRow
                        key={row.project_id}
                        hover
                        sx={{ cursor: 'pointer' }}
                        onClick={() => navigate(`/admin/projects/${row.project_id}`, { state: { tab: 'Overview' } })}
                        data-testid={`overview-row-${row.project_id}`}
                      >
                        <TableCell>{row.name}</TableCell>
                        <TableCell>
                          <code>{row.budget_code}</code>
                        </TableCell>
                        {showWorkspace && <TableCell>{wsLabel ? wsLabel(row.workspace_id) : row.workspace_id}</TableCell>}
                        <TableCell align="right" data-testid={`overview-period-spent-${row.project_id}`}>
                          {p.mixed_currency ? formatSpend(p.spent_by_currency) : formatPeriodAmount(p.spent, p)}
                          {p.monthly_budget !== null && p.monthly_budget !== undefined && !p.mixed_currency && (
                            <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                              {formatPercent(p.usage)}
                            </Typography>
                          )}
                        </TableCell>
                        <TableCell align="right">{formatCeiling(p)}</TableCell>
                        <TableCell align="right" data-testid={`overview-forecast-${row.project_id}`}>
                          {p.forecast === null || p.forecast === undefined ? (
                            '—'
                          ) : (
                            <Tooltip title="Estimate: spend so far over the elapsed part of the period">
                              <span>~{formatPeriodAmount(p.forecast, p)}</span>
                            </Tooltip>
                          )}
                        </TableCell>
                        <TableCell align="right">{formatPeriodAmount(p.allocated, p)}</TableCell>
                        <TableCell align="right">
                          {formatCount(row.active_members)} / {formatCount(row.total_members)}
                        </TableCell>
                        <TableCell align="right">{formatSpend(row.spent)}</TableCell>
                        <TableCell align="right">{formatCount(row.range?.total_tokens)}</TableCell>
                        <TableCell align="right">{formatCount(row.range?.requests)}</TableCell>
                        <TableCell>
                          <Sparkline daily={(row.daily || []).slice(-30)} testId={`sparkline-${row.project_id}`} />
                        </TableCell>
                        <TableCell>
                          <ProjectFlags row={row} />
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </Box>
          )}
          <ExportButtons range={range} />
        </>
      )}
    </Box>
  );
};

export default OrgOverview;
