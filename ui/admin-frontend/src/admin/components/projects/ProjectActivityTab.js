import React, { useEffect, useState } from 'react';
import { Alert, Box, Table, TableBody, TableCell, TableHead, TablePagination, TableRow, Typography } from '@mui/material';
import { usePermissions } from '../../context/PermissionsContext';
import { P } from '../../rbac/permissions';
import { getProjectActivity } from '../../services/projectsService';
import { isEnterpriseFeature, isPermissionDenied } from '../../utils/apiErrors';

const PAGE_SIZE = 25;

/**
 * The project's Activity tab: the audit trail filtered to the project
 * (resource type project, its id). Reading it needs audit read; without it
 * the tab says so instead of calling the API.
 */
const ProjectActivityTab = ({ projectId }) => {
  const { canAnywhere, can } = usePermissions();
  const allowed = (canAnywhere || can)(P.AUDIT_READ);
  const [page, setPage] = useState(0);
  const [data, setData] = useState({ records: [], total: 0 });
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    if (!allowed) return undefined;
    let live = true;
    setLoading(true);
    getProjectActivity(projectId, { page: page + 1, pageSize: PAGE_SIZE })
      .then((d) => {
        if (!live) return;
        setData(d);
        setError('');
      })
      .catch((err) => {
        if (!live) return;
        if (isPermissionDenied(err)) setError('Your role does not include access to the audit trail.');
        else if (isEnterpriseFeature(err)) setError('The audit trail is an Enterprise feature.');
        else setError(err.message || 'Failed to load the activity');
      })
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [projectId, page, allowed]);

  if (!allowed) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-activity-denied">
        The project&apos;s activity comes from the audit trail, which your role does not include.
      </Typography>
    );
  }

  return (
    <Box data-testid="project-activity-tab">
      {error && <Alert severity="error">{error}</Alert>}
      {!loading && !error && data.records.length === 0 && (
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-activity-empty">
          No activity recorded for this project yet.
        </Typography>
      )}
      {!error && data.records.length > 0 && (
        <>
          <Table size="small">
            <TableHead>
              <TableRow>
                <TableCell>When</TableCell>
                <TableCell>Who</TableCell>
                <TableCell>Action</TableCell>
                <TableCell align="right">Status</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {data.records.map((r) => (
                <TableRow key={r.id} data-testid="project-activity-row">
                  <TableCell>{r.timestamp ? new Date(r.timestamp).toLocaleString() : ''}</TableCell>
                  <TableCell>{r.user_name || r.user || (r.user_id ? `User ${r.user_id}` : 'System')}</TableCell>
                  <TableCell>{r.action}</TableCell>
                  <TableCell align="right">{r.status || ''}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <TablePagination
            component="div"
            count={data.total}
            page={page}
            rowsPerPage={PAGE_SIZE}
            rowsPerPageOptions={[PAGE_SIZE]}
            onPageChange={(_, p) => setPage(p)}
          />
        </>
      )}
    </Box>
  );
};

export default ProjectActivityTab;
