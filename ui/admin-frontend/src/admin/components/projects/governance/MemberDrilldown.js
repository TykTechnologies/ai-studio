import React, { useEffect, useState } from 'react';
import { Link as RouterLink } from 'react-router-dom';
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  Link,
  Typography,
} from '@mui/material';
import { getProjectMemberUsage } from '../../../services/projectGovernanceService';
import { StatTile, TileRow } from './GovernanceParts';
import SpendOverTime from './SpendOverTime';
import ModelsTable from './ModelsTable';
import { formatCount, formatDateTime, formatPercent, formatSpend } from './governanceFormat';
import { formatMoney } from '../../../../portal/utils/currency';
import { usePermissions } from '../../../context/PermissionsContext';
import { P } from '../../../rbac/permissions';

/**
 * One member's figures in a project (DESIGN 13.3): their allocation this
 * period, their spend and tokens over the range by day, the models they
 * used, and a link to the user's spend across all their projects.
 */
const MemberDrilldown = ({ projectId, userId, range, currency, onClose }) => {
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  // The user page needs users read, which a Lead or Coordinator may lack.
  const { canAnywhere, can } = usePermissions();
  const canReadUsers = (canAnywhere || can)(P.USERS_READ);

  useEffect(() => {
    if (!userId) return undefined;
    let live = true;
    setData(null);
    setError('');
    getProjectMemberUsage(projectId, userId, range)
      .then((d) => live && setData(d))
      .catch((err) => live && setError(err.message || 'Failed to load the member'));
    return () => {
      live = false;
    };
  }, [projectId, userId, range]);

  const hasAllocation = data && data.allocation !== null && data.allocation !== undefined;

  return (
    <Dialog open={!!userId} onClose={onClose} maxWidth="lg" fullWidth data-testid="member-drilldown">
      <DialogTitle>{data ? data.name || data.email : 'Member'}</DialogTitle>
      <DialogContent>
        {error && <Alert severity="error">{error}</Alert>}
        {!data && !error && <CircularProgress size={24} />}
        {data && (
          <>
            <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div" sx={{ mb: 2 }}>
              {data.email} · {data.status === 'suspended' ? 'Suspended' : 'Active'} · last active{' '}
              {formatDateTime(data.range?.last_active)}
            </Typography>
            <TileRow>
              <StatTile
                label="Allocation this period"
                value={hasAllocation ? formatMoney(data.allocation, currency) : 'No limit'}
                sub={data.on_default ? "The project's default" : hasAllocation ? 'Set for this member' : undefined}
                testId="member-allocation"
              />
              <StatTile
                label="Spent this period"
                value={formatMoney(data.period_spent, currency)}
                sub={hasAllocation ? `${formatPercent(data.period_usage)} of the allocation` : undefined}
                tone={hasAllocation && data.period_usage >= 100 ? 'error' : undefined}
                testId="member-period-spent"
              />
              <StatTile label="Spend in range" value={formatSpend(data.range?.spent)} testId="member-range-spent" />
              <StatTile
                label="Tokens in range"
                value={formatCount(data.range?.total_tokens)}
                sub={`${formatCount(data.range?.requests)} requests`}
                testId="member-range-tokens"
              />
            </TileRow>
            <Typography variant="headingSmall" component="h4" sx={{ mb: 1 }}>
              Spend over time
            </Typography>
            <SpendOverTime
              stacks={data.daily?.length ? [{ key: 'member', label: 'Spend', daily: data.daily }] : []}
              height={200}
              testId="member-spend"
            />
            <Typography variant="headingSmall" component="h4" sx={{ mt: 3, mb: 1 }}>
              Models used
            </Typography>
            <ModelsTable models={data.models} testId="member-models" />
          </>
        )}
      </DialogContent>
      <DialogActions>
        {data && canReadUsers && (
          <Box sx={{ flex: 1, pl: 2 }}>
            <Link component={RouterLink} to={`/admin/users/${data.user_id}`} data-testid="member-user-link">
              Spend across all their projects
            </Link>
          </Box>
        )}
        <Button onClick={onClose}>Close</Button>
      </DialogActions>
    </Dialog>
  );
};

export default MemberDrilldown;
