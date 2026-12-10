import React, { useEffect, useMemo, useState } from 'react';
import { Grid } from '@mui/material';
import RelationshipPicker from '../common/relationship-picker';
import apiClient from '../../utils/apiClient';
import { listAll } from '../../utils/listAll';
import { PROJECT_ROLES } from '../../services/projectsService';

/** The users a project role may go to: enabled, not service accounts. */
export const roleCandidates = (users) =>
  (users || [])
    .filter((u) => u.attributes?.account_type !== 'service' && u.attributes?.disabled !== true)
    .map((u) => ({ id: String(u.id), name: u.attributes?.name || u.attributes?.email || String(u.id), email: u.attributes?.email || '' }));

/**
 * ProjectRolesField picks a project's Leads and Coordinators (one role per
 * user: a user picked as Lead is not offered as Coordinator). `value` is
 * [{ user_id, role, name, email }]; `onChange` gets the whole new list.
 * Assigning roles needs projects write (administrators only).
 */
const ProjectRolesField = ({ value = [], onChange, disabled = false }) => {
  const [users, setUsers] = useState([]);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let live = true;
    listAll(apiClient, '/users')
      .then((r) => live && setUsers(roleCandidates(r.data?.data)))
      .catch(() => live && setUsers([]))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, []);

  const pick = (role) =>
    value
      .filter((r) => r.role === role)
      .map((r) => users.find((u) => u.id === String(r.user_id)) || { id: String(r.user_id), name: r.name || r.email || String(r.user_id) });

  const leads = pick(PROJECT_ROLES.LEAD);
  const coordinators = pick(PROJECT_ROLES.COORDINATOR);
  const taken = useMemo(() => new Set(value.map((r) => String(r.user_id))), [value]);

  const setRole = (role) => (items) => {
    const others = value.filter((r) => r.role !== role && !items.some((i) => i.id === String(r.user_id)));
    onChange([...others, ...items.map((i) => ({ user_id: Number(i.id), role, name: i.name, email: i.email }))]);
  };

  const options = (role) => users.filter((u) => !taken.has(u.id) || value.some((r) => r.role === role && String(r.user_id) === u.id));

  return (
    <Grid container spacing={2} data-testid="project-roles-field">
      <Grid item xs={12}>
        <RelationshipPicker
          label="Project Leads"
          itemLabel="Lead"
          value={leads}
          onChange={setRole(PROJECT_ROLES.LEAD)}
          options={options(PROJECT_ROLES.LEAD)}
          loading={loading}
          disabled={disabled}
          getOptionSecondary={(u) => u.email || undefined}
          helperText="Leads manage people, the assets they are entitled to, and member allocations."
        />
      </Grid>
      <Grid item xs={12}>
        <RelationshipPicker
          label="Project Coordinators"
          itemLabel="Coordinator"
          value={coordinators}
          onChange={setRole(PROJECT_ROLES.COORDINATOR)}
          options={options(PROJECT_ROLES.COORDINATOR)}
          loading={loading}
          disabled={disabled}
          getOptionSecondary={(u) => u.email || undefined}
          helperText="Coordinators invite, suspend and remove members."
        />
      </Grid>
    </Grid>
  );
};

export default ProjectRolesField;
