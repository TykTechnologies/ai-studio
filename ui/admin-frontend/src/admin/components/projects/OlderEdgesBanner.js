import React, { useEffect, useState } from 'react';
import { Alert, AlertTitle, Box, Typography } from '@mui/material';
import { getProjectOlderEdges } from '../../services/projectsService';

/** The namespace as the admin UI names it: '' is the global one. */
const namespaceLabel = (ns) => (ns === '' ? 'global' : ns);

/**
 * Warns when edges serving this project's Apps were released before
 * projects_v1 (GET /projects/{id}/older-edges): they refuse personal project
 * keys and X-Tyk-Project resolution until upgraded. Shows nothing when the
 * list is empty or the caller cannot read it.
 */
const OlderEdgesBanner = ({ projectId }) => {
  const [edges, setEdges] = useState([]);

  useEffect(() => {
    let live = true;
    getProjectOlderEdges(projectId)
      .then((list) => {
        if (live) setEdges(list);
      })
      .catch(() => {
        if (live) setEdges([]);
      });
    return () => {
      live = false;
    };
  }, [projectId]);

  if (edges.length === 0) return null;
  return (
    <Alert severity="warning" sx={{ mb: 2 }} data-testid="project-older-edges">
      <AlertTitle>
        {edges.length === 1 ? '1 edge gateway needs an upgrade' : `${edges.length} edge gateways need an upgrade`}
      </AlertTitle>
      <Typography variant="bodyMediumDefault" component="p" sx={{ mb: 1 }}>
        These edge gateways serve this project's Apps but were released before project support. They refuse
        personal project keys and the X-Tyk-Project header until they are upgraded.
      </Typography>
      <Box component="ul" sx={{ m: 0, pl: 3 }}>
        {edges.map((e) => (
          <li key={e.edge_id} data-testid="project-older-edge">
            {e.edge_id} (namespace {namespaceLabel(e.namespace)}, version {e.version || 'unknown'})
          </li>
        ))}
      </Box>
    </Alert>
  );
};

export default OlderEdgesBanner;
