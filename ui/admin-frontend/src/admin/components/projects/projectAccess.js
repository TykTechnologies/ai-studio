import { useEffect, useState } from 'react';
import { P } from '../../rbac/permissions';
import { getMyProjectRoles, PROJECT_ROLES } from '../../services/projectsService';

/**
 * What the signed-in user may do on one project in the admin UI (DESIGN
 * section 10). An administrator holds projects write (or delete) in the
 * project's Workspace; a Project Lead edits the assets (only those they are
 * entitled to add) and allocations; a Coordinator reads. The server checks
 * every call; this only decides which controls show.
 *
 * @param {object} project the JSON:API project ({ id, attributes })
 * @param {function} canIn usePermissions().canIn
 * @param {string} role the user's role on the project ('' for none)
 */
export const projectAccess = (project, canIn, role = '') => {
  const ws = project?.attributes?.workspace_id;
  const write = Boolean(project) && canIn(ws, P.PROJECTS_WRITE);
  const lead = role === PROJECT_ROLES.LEAD;
  return {
    // Administrators: name, code, budget, roles, archive.
    admin: write,
    canDelete: Boolean(project) && canIn(ws, P.PROJECTS_DELETE),
    // Assets: administrators (any asset) and Leads (their own entitlements).
    canEditAssets: write || lead,
    // A Lead's picker offers only the assets they could use themselves.
    entitledOnly: !write && lead,
    // Invites (send, resend, revoke) and members (suspend, reactivate,
    // remove): administrators, Leads and Coordinators.
    canManageMembers: write || lead || role === PROJECT_ROLES.COORDINATOR,
    // The default and per-member allocations: administrators and Leads.
    canAllocate: write || lead,
    // The ceiling, period, enforcement and reset: administrators only.
    canEditBudget: write,
    role,
  };
};

/**
 * useMyProjectRoles loads the caller's project roles once (GET /rbac/me):
 * { roles: Map(projectId → role), loaded }. Empty without any; with
 * enabled false nothing is fetched.
 */
export const useMyProjectRoles = (enabled = true) => {
  const [state, setState] = useState({ roles: new Map(), loaded: false });
  useEffect(() => {
    if (!enabled) return undefined;
    let live = true;
    getMyProjectRoles().then((list) => {
      if (!live) return;
      setState({ roles: new Map(list.map((r) => [String(r.project_id), r.role])), loaded: true });
    });
    return () => {
      live = false;
    };
  }, [enabled]);
  return state;
};
