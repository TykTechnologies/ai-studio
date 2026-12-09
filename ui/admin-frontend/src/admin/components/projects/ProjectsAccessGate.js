import React from 'react';
import { usePermissions } from '../../context/PermissionsContext';
import { P } from '../../rbac/permissions';
import PermissionDeniedPanel from '../rbac/PermissionDeniedPanel';
import { useMyProjectRoles } from './projectAccess';

/**
 * Route guard of the Projects pages: projects read (globally or in a
 * Workspace), or a Project Lead or Coordinator role on any project, which
 * the permission list does not show (DESIGN section 10). The API still
 * decides what each page shows.
 */
const ProjectsAccessGate = ({ children }) => {
  const access = usePermissions();
  const can = access.canAnywhere || access.can;
  const held = can(P.PROJECTS_READ);
  const { roles, loaded } = useMyProjectRoles(!held);
  if (held) return children;
  if (!loaded) return null;
  if (roles.size > 0) return children;
  return <PermissionDeniedPanel required={[P.PROJECTS_READ]} />;
};

export default ProjectsAccessGate;
