import React, { useEffect, useState } from 'react';
import {
  Alert,
  Box,
  Chip,
  CircularProgress,
  Paper,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from '@mui/material';
import { getProjectOverview } from '../../../services/projectGovernanceService';
import { ExportButtons, MixedCurrencyNote, RangeBar, StatTile, TileRow } from './GovernanceParts';
import SpendOverTime from './SpendOverTime';
import TokenMix from './TokenMix';
import ModelsTable from './ModelsTable';
import MemberDrilldown from './MemberDrilldown';
import {
  allocationState,
  currencyOf,
  defaultRange,
  formatCeiling,
  formatCount,
  formatDateTime,
  formatPercent,
  formatPeriodAmount,
  formatPeriodDates,
  formatSpend,
  isMixed,
} from './governanceFormat';

const ASSET_TYPE_LABELS = {
  llm: 'Model provider',
  model_router: 'Model router',
  semantic_router: 'Semantic router',
  datasource: 'Data source',
  tool: 'Tool',
  mcp_server: 'MCP server',
  plugin_resource: 'Resource',
};

const Section = ({ title, children, testId }) => (
  <Paper variant="outlined" sx={{ p: 2, mb: 3 }} data-testid={testId}>
    <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
      {title}
    </Typography>
    {children}
  </Paper>
);

const highlight = { over: 'rgba(211, 47, 47, 0.08)', near: 'rgba(237, 108, 2, 0.08)' };

/**
 * A project's Overview tab (DESIGN 13.2): the current period's tiles, spend
 * over time stacked by model or member, the token mix, the members table
 * (near or over allocation highlighted; a row opens the member's
 * drill-down), spend by model, API against chat, and the access snapshot.
 */
const ProjectOverviewTab = ({ projectId }) => {
  const [range, setRange] = useState(defaultRange);
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [stackBy, setStackBy] = useState('model');
  const [member, setMember] = useState(null);

  useEffect(() => {
    let live = true;
    setLoading(true);
    getProjectOverview(projectId, range)
      .then((d) => {
        if (!live) return;
        setData(d);
        setError('');
      })
      .catch((err) => live && setError(err.message || 'Failed to load the overview'))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [projectId, range]);

  const p = data?.period || {};
  const r = data?.range || {};
  const hasCeiling = p.monthly_budget !== null && p.monthly_budget !== undefined;
  const periodCurrency = currencyOf(p.spent_by_currency) || '';

  return (
    <Box data-testid="project-overview">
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
          {(p.mixed_currency || isMixed(r.spent)) && <MixedCurrencyNote />}
          <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div" sx={{ mb: 1 }}>
            Current budget period: {formatPeriodDates(p)}
          </Typography>
          <TileRow>
            <StatTile
              label="Spent this period"
              value={p.mixed_currency ? formatSpend(p.spent_by_currency) : formatPeriodAmount(p.spent, p)}
              sub={hasCeiling ? `${formatPercent(p.usage)} of ${formatCeiling(p)}` : 'No ceiling'}
              tone={p.blocking ? 'error' : p.over_budget ? 'warning' : undefined}
              testId="tile-period-spent"
            />
            <StatTile
              label="Forecast to period end"
              value={p.forecast === null || p.forecast === undefined ? '—' : `~${formatPeriodAmount(p.forecast, p)}`}
              sub={
                p.forecast === null || p.forecast === undefined
                  ? 'Shown after 48 hours of the period'
                  : 'Estimate from the spend so far'
              }
              tone={hasCeiling && p.forecast > p.monthly_budget ? 'warning' : undefined}
              testId="tile-forecast"
            />
            <StatTile
              label="Allocated"
              value={formatPeriodAmount(p.allocated, p)}
              sub={
                hasCeiling
                  ? p.over_allocated
                    ? `${formatPeriodAmount(-p.unallocated, p)} over the ceiling`
                    : `${formatPeriodAmount(p.unallocated, p)} unallocated`
                  : undefined
              }
              tone={p.over_allocated ? 'warning' : undefined}
              testId="tile-allocated"
            />
            <StatTile
              label="Active members"
              value={`${formatCount(data.active_members)} / ${formatCount(data.total_members)}`}
              testId="tile-members"
            />
            <StatTile
              label="Cost per active member"
              value={
                Object.keys(data.cost_per_active_member || {}).length ? formatSpend(data.cost_per_active_member) : '—'
              }
              sub="In the range"
              testId="tile-cost-per-member"
            />
          </TileRow>

          <Section title="Spend over time" testId="section-spend">
            <ToggleButtonGroup
              size="small"
              exclusive
              value={stackBy}
              onChange={(_, v) => v && setStackBy(v)}
              sx={{ mb: 2 }}
            >
              <ToggleButton value="model" data-testid="stack-by-model">
                By model
              </ToggleButton>
              <ToggleButton value="member" data-testid="stack-by-member">
                By member
              </ToggleButton>
            </ToggleButtonGroup>
            <SpendOverTime stacks={stackBy === 'model' ? data.by_model_daily : data.by_member_daily} />
          </Section>

          <Box sx={{ display: 'flex', gap: 3, flexWrap: 'wrap' }}>
            <Box sx={{ flex: '2 1 400px' }}>
              <Section title="Token mix" testId="section-tokens">
                <TokenMix usage={r} />
              </Section>
            </Box>
            <Box sx={{ flex: '1 1 260px' }}>
              <Section title="API and chat" testId="section-api-chat">
                <Typography variant="bodyMediumDefault" component="div" data-testid="api-spent">
                  API: {formatSpend(r.api_spent)}
                </Typography>
                <Typography variant="bodyMediumDefault" component="div" data-testid="chat-spent">
                  Chat: {formatSpend(r.chat_spent)}
                </Typography>
              </Section>
            </Box>
          </Box>

          <Section title="Members" testId="section-members">
            {(data.members || []).length === 0 ? (
              <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
                No members yet.
              </Typography>
            ) : (
              <Box sx={{ overflowX: 'auto' }}>
                <Table size="small" data-testid="members-table">
                  <TableHead>
                    <TableRow>
                      <TableCell>Member</TableCell>
                      <TableCell align="right">Allocation</TableCell>
                      <TableCell align="right">Spent this period</TableCell>
                      <TableCell align="right">Used</TableCell>
                      <TableCell align="right">Range spend</TableCell>
                      <TableCell align="right">Tokens</TableCell>
                      <TableCell align="right">Requests</TableCell>
                      <TableCell align="right">Share</TableCell>
                      <TableCell>Last active</TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {data.members.map((m) => {
                      const state = allocationState(m);
                      const hasAllocation = m.allocation !== null && m.allocation !== undefined;
                      return (
                        <TableRow
                          key={m.user_id}
                          hover
                          sx={{ cursor: 'pointer', bgcolor: highlight[state] }}
                          onClick={() => setMember(m.user_id)}
                          data-testid={`member-row-${m.user_id}`}
                          data-allocation-state={state || 'ok'}
                        >
                          <TableCell>
                            {m.name || m.email}
                            {m.status === 'suspended' && (
                              <Chip size="small" label="Suspended" sx={{ ml: 1 }} variant="outlined" />
                            )}
                          </TableCell>
                          <TableCell align="right">
                            {hasAllocation ? formatPeriodAmount(m.allocation, p) : 'No limit'}
                            {m.on_default && hasAllocation && (
                              <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                                default
                              </Typography>
                            )}
                          </TableCell>
                          <TableCell align="right">{formatPeriodAmount(m.spent, p)}</TableCell>
                          <TableCell align="right">{hasAllocation ? formatPercent(m.member_usage) : '—'}</TableCell>
                          <TableCell align="right">{formatSpend(m.range?.spent)}</TableCell>
                          <TableCell align="right">{formatCount(m.range?.total_tokens)}</TableCell>
                          <TableCell align="right">{formatCount(m.range?.requests)}</TableCell>
                          <TableCell align="right">{formatPercent(m.share)}</TableCell>
                          <TableCell>{formatDateTime(m.range?.last_active)}</TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </Box>
            )}
          </Section>

          <Section title="By model" testId="section-models">
            <ModelsTable models={data.models} />
          </Section>

          <Section title="Access" testId="section-access">
            {(data.access || []).length === 0 ? (
              <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
                The project gives no assets.
              </Typography>
            ) : (
              <Table size="small" data-testid="access-table">
                <TableHead>
                  <TableRow>
                    <TableCell>Asset</TableCell>
                    <TableCell>Type</TableCell>
                    <TableCell align="right">Privacy level</TableCell>
                    <TableCell align="right">Members holding it</TableCell>
                    <TableCell>Since</TableCell>
                  </TableRow>
                </TableHead>
                <TableBody>
                  {data.access.map((a) => (
                    <TableRow key={`${a.type}/${a.id}`}>
                      <TableCell>{a.name || `${ASSET_TYPE_LABELS[a.type] || a.type} ${a.id}`}</TableCell>
                      <TableCell>{ASSET_TYPE_LABELS[a.type] || a.type}</TableCell>
                      <TableCell align="right">
                        {a.privacy_score === null || a.privacy_score === undefined ? '—' : a.privacy_score}
                      </TableCell>
                      <TableCell align="right">{formatCount(a.members)}</TableCell>
                      <TableCell>{formatDateTime(a.since)}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </Section>

          <ExportButtons range={range} projectId={projectId} />
          <MemberDrilldown
            projectId={projectId}
            userId={member}
            range={range}
            currency={periodCurrency}
            onClose={() => setMember(null)}
          />
        </>
      )}
    </Box>
  );
};

export default ProjectOverviewTab;
