import React from 'react';
import { Alert, AlertTitle, Box, Typography } from '@mui/material';

/** The namespace as the admin UI names it: '' is the global one. */
const namespaceLabel = (ns) => (ns === '' ? 'global' : ns);

export const count = (n) => (n === 1 ? '1 edge gateway' : `${n} edge gateways`);

export const EdgeList = ({ edges, testId }) => (
  <Box component="ul" sx={{ m: 0, pl: 3 }}>
    {edges.map((e) => (
      <li key={e.edge_id} data-testid={testId}>
        {e.edge_id} (namespace {namespaceLabel(e.namespace)}, version {e.version || 'unknown'})
      </li>
    ))}
  </Box>
);

/**
 * Warns about edge gateways serving project Apps that refuse personal
 * project keys (the older-edges endpoints): `older` were released before
 * project support (projects_v1) and also ignore X-Tyk-Project;
 * `withoutPersonalKeys` support projects but run without full credential
 * sync. Each list gets its own warning; empty lists show nothing. `what`
 * names whose Apps they serve ("project Apps", "this project's Apps").
 */
const ProjectEdgeWarnings = ({ older = [], withoutPersonalKeys = [], what = 'project Apps' }) => (
  <>
    {older.length > 0 && (
      <Alert severity="warning" sx={{ mb: 2 }} data-testid="older-edges-warning">
        <AlertTitle>{`${count(older.length)} ${older.length === 1 ? 'needs' : 'need'} an upgrade`}</AlertTitle>
        <Typography variant="bodyMediumDefault" component="p" sx={{ mb: 1 }}>
          These edge gateways serve {what} but were released before project support. They refuse personal project keys, and
          ignore the X-Tyk-Project header (passing it on to the vendor), until they are upgraded.
        </Typography>
        <EdgeList edges={older} testId="older-edge" />
      </Alert>
    )}
    {withoutPersonalKeys.length > 0 && (
      <Alert severity="warning" sx={{ mb: 2 }} data-testid="no-personal-keys-warning">
        <AlertTitle>{`${count(withoutPersonalKeys.length)} refuse${withoutPersonalKeys.length === 1 ? 's' : ''} personal keys`}</AlertTitle>
        <Typography variant="bodyMediumDefault" component="p" sx={{ mb: 1 }}>
          These edge gateways serve {what} but run without full credential sync, so they refuse personal project keys
          (personal_keys_unavailable). Set <code>EDGE_CREDENTIAL_SYNC=full</code> on them for personal keys to work there.
        </Typography>
        <EdgeList edges={withoutPersonalKeys} testId="no-personal-keys-edge" />
      </Alert>
    )}
  </>
);

export default ProjectEdgeWarnings;
