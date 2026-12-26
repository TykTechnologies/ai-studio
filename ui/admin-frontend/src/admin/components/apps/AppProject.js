import React, { useEffect, useState } from 'react';
import { Link as RouterLink } from 'react-router-dom';
import { Alert, FormControl, FormHelperText, InputLabel, Link, MenuItem, Select } from '@mui/material';
import { usePermissions } from '../../context/PermissionsContext';
import { useEdition } from '../../context/EditionContext';
import { P } from '../../rbac/permissions';
import { listProjects } from '../../services/projectsService';

/**
 * Projects on Apps (Enterprise; DESIGN D10 and section 12).
 *
 * A member App (managed_by_project) is made and kept by its project: its
 * assets, owner, Workspace, budget, period and name change only through the
 * project, and the App API refuses them (409 managed_by_project).
 * ManagedByProjectBanner says so and links the project.
 *
 * An ordinary App may be pinned to a project for charging only ("Charge to
 * project"): an administrator's decision, which needs apps publish and
 * projects read in the App's Workspace, to an active project in the same
 * Workspace.
 */

/** True when the App's attributes say it is a member App. */
export const isMemberApp = (attributes) => attributes?.managed_by_project === true;

/** Read-only notice on a member App, linking its project. */
export const ManagedByProjectBanner = ({ attributes }) => {
  if (!isMemberApp(attributes)) return null;
  const pid = attributes.project_id;
  return (
    <Alert severity="info" sx={{ mb: 2 }} data-testid="managed-by-project-banner">
      Managed by project{' '}
      {pid ? (
        <Link component={RouterLink} to={`/admin/projects/${pid}`} data-testid="managed-by-project-link">
          {attributes.budget_code || `#${pid}`}
        </Link>
      ) : (
        attributes.budget_code
      )}
      . Its assets, owner, Workspace, budget and name follow the project; change them there, or remove the member to retire it.
    </Alert>
  );
};

/** Whether the caller may pin an App in this Workspace to a project. */
export const useCanPinApp = (workspaceId) => {
  const { canIn, can } = usePermissions();
  const { isEnterprise } = useEdition();
  const check = canIn ? (perm) => canIn(workspaceId, perm) : can;
  return Boolean(isEnterprise) && check(P.APPS_PUBLISH) && check(P.PROJECTS_READ);
};

/**
 * "Charge to project" on an ordinary App: the active projects of its
 * Workspace, or none. `value` is the project id (null for none).
 */
export const AppProjectField = ({ workspaceId, value, onChange, error = '' }) => {
  const [projects, setProjects] = useState([]);

  useEffect(() => {
    let live = true;
    const params = { status: 'active', page_size: 500 };
    if (workspaceId) params.workspace_id = workspaceId;
    listProjects(params)
      .then((r) => live && setProjects(r.data))
      .catch(() => live && setProjects([]));
    return () => {
      live = false;
    };
  }, [workspaceId]);

  const ids = new Set(projects.map((p) => Number(p.id)));
  const current = value === null || value === undefined ? '' : Number(value);
  return (
    <FormControl fullWidth error={Boolean(error)}>
      <InputLabel id="app-project-label" shrink>Charge to project</InputLabel>
      <Select
        labelId="app-project-label"
        label="Charge to project"
        value={current === '' || ids.has(current) ? current : ''}
        onChange={(e) => onChange(e.target.value === '' ? null : Number(e.target.value))}
        data-testid="app-project-select"
        displayEmpty
        notched
      >
        <MenuItem value="">None</MenuItem>
        {projects.map((p) => (
          <MenuItem key={p.id} value={Number(p.id)}>
            {p.attributes?.name} ({p.attributes?.budget_code})
          </MenuItem>
        ))}
      </Select>
      <FormHelperText>
        {error || "The App's spend is charged to this project's budget code. It keeps its own assets and key."}
      </FormHelperText>
    </FormControl>
  );
};
