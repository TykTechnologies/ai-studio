import React, { useEffect, useState } from 'react';
import { Link as RouterLink } from 'react-router-dom';
import { Alert, Box, Link, Table, TableBody, TableCell, TableHead, TableRow, Typography } from '@mui/material';
import { getUserProjects } from '../../services/projectGovernanceService';
import { isEnterpriseFeature, isPermissionDenied } from '../../utils/apiErrors';
import { MixedCurrencyNote, RangeBar } from '../projects/governance/GovernanceParts';
import { defaultRange, formatCount, formatDateTime, formatSpend, isMixed } from '../projects/governance/governanceFormat';

/**
 * A user's spend in each of their projects and outside projects for a
 * range (DESIGN 13.4: one user's spend across all their projects).
 * Hidden in Community Edition and from callers without access to Projects.
 */
const UserProjectsSection = ({ userId }) => {
  const [range, setRange] = useState(defaultRange);
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [hidden, setHidden] = useState(false);

  useEffect(() => {
    let live = true;
    getUserProjects(userId, range)
      .then((d) => {
        if (!live) return;
        setData(d);
        setError('');
      })
      .catch((err) => {
        if (!live) return;
        if (isEnterpriseFeature(err) || isPermissionDenied(err) || err.status === 403) setHidden(true);
        else setError(err.message || "Failed to load the user's projects");
      });
    return () => {
      live = false;
    };
  }, [userId, range]);

  if (hidden) return null;

  const rows = data?.projects || [];
  const showsOutside = data && data.outside_spent !== null && data.outside_spent !== undefined;
  const mixed = rows.some((r) => isMixed(r.range?.spent)) || (showsOutside && isMixed(data.outside_spent));

  return (
    <Box mt={4} mb={2} data-testid="user-projects">
      <Typography variant="h5" sx={{ color: 'black', mb: 2 }}>
        Projects
      </Typography>
      <RangeBar range={range} onChange={setRange} />
      {error && <Alert severity="error">{error}</Alert>}
      {data && (
        <>
          {mixed && <MixedCurrencyNote />}
          <Table size="small" data-testid="user-projects-table">
            <TableHead>
              <TableRow>
                <TableCell>Project</TableCell>
                <TableCell>Budget code</TableCell>
                <TableCell>Membership</TableCell>
                <TableCell align="right">Spend</TableCell>
                <TableCell align="right">Tokens</TableCell>
                <TableCell align="right">Requests</TableCell>
                <TableCell>Last active</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.length === 0 && (
                <TableRow>
                  <TableCell colSpan={7} data-testid="user-projects-empty">
                    Not a member of any project
                  </TableCell>
                </TableRow>
              )}
              {rows.map((r) => (
                <TableRow key={r.project_id} data-testid={`user-project-${r.project_id}`}>
                  <TableCell>
                    <Link component={RouterLink} to={`/admin/projects/${r.project_id}`}>
                      {r.name}
                    </Link>
                  </TableCell>
                  <TableCell>
                    <code>{r.budget_code}</code>
                  </TableCell>
                  <TableCell>{r.status === 'suspended' ? 'Suspended' : r.status === 'removed' ? 'Removed' : 'Active'}</TableCell>
                  <TableCell align="right">{formatSpend(r.range?.spent)}</TableCell>
                  <TableCell align="right">{formatCount(r.range?.total_tokens)}</TableCell>
                  <TableCell align="right">{formatCount(r.range?.requests)}</TableCell>
                  <TableCell>{formatDateTime(r.range?.last_active)}</TableCell>
                </TableRow>
              ))}
              {showsOutside && (
                <TableRow data-testid="user-projects-outside">
                  <TableCell colSpan={3}>
                    <em>Outside projects</em> (their own Apps and chat)
                  </TableCell>
                  <TableCell align="right">{formatSpend(data.outside_spent)}</TableCell>
                  <TableCell align="right">{formatCount(data.outside?.total_tokens)}</TableCell>
                  <TableCell align="right">{formatCount(data.outside?.requests)}</TableCell>
                  <TableCell>{formatDateTime(data.outside?.last_active)}</TableCell>
                </TableRow>
              )}
            </TableBody>
          </Table>
        </>
      )}
    </Box>
  );
};

export default UserProjectsSection;
