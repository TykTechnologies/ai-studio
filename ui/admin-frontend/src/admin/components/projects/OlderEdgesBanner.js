import React, { useEffect, useState } from 'react';
import { getProjectOlderEdges } from '../../services/projectsService';
import ProjectEdgeWarnings from './ProjectEdgeWarnings';

const NONE = { older: [], withoutPersonalKeys: [] };

/**
 * Warns about edges serving this project's Apps that refuse personal project
 * keys (GET /projects/{id}/older-edges): edges released before projects_v1,
 * and edges without full credential sync (without_personal_keys). Shows
 * nothing when both lists are empty or the caller cannot read them.
 */
const OlderEdgesBanner = ({ projectId }) => {
  const [edges, setEdges] = useState(NONE);

  useEffect(() => {
    let live = true;
    getProjectOlderEdges(projectId)
      .then((result) => {
        if (live) setEdges(result || NONE);
      })
      .catch(() => {
        if (live) setEdges(NONE);
      });
    return () => {
      live = false;
    };
  }, [projectId]);

  return (
    <ProjectEdgeWarnings
      older={edges.older}
      withoutPersonalKeys={edges.withoutPersonalKeys}
      what="this project's Apps"
    />
  );
};

export default OlderEdgesBanner;
