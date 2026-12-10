import React from 'react';
import { Box, Chip, Grid, Typography } from '@mui/material';
import { PROJECT_ROLES } from '../../services/projectsService';
import { formatBudget } from './projectFormat';

const Field = ({ label, children, testId }) => (
  <Grid item xs={12} md={6} data-testid={testId}>
    <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
      {label}
    </Typography>
    <Typography variant="bodyLargeDefault" component="div">
      {children}
    </Typography>
  </Grid>
);

const people = (roles, role) => roles.filter((r) => r.role === role);

/**
 * The project's Details tab: what it is (name, budget code, Workspace,
 * description, status), its budget settings and who leads it. Read only;
 * administrators change it on the Settings tab.
 */
const ProjectDetailsTab = ({ project, roles = [], workspaceName = '' }) => {
  const a = project?.attributes || {};
  const list = (role) => {
    const holders = people(roles, role);
    if (holders.length === 0) return <span>None</span>;
    return (
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
        {holders.map((r) => (
          <Chip key={r.user_id} size="small" label={r.name || r.email || `User ${r.user_id}`} />
        ))}
      </Box>
    );
  };
  return (
    <Grid container spacing={3} data-testid="project-details-tab">
      <Field label="Budget code" testId="project-detail-code">
        <code>{a.budget_code}</code>
      </Field>
      {workspaceName && <Field label="Workspace">{workspaceName}</Field>}
      <Field label="Status">{a.status === 'archived' ? 'Archived' : 'Active'}</Field>
      <Field label="Created">{a.created_at ? new Date(a.created_at).toLocaleDateString() : ''}</Field>
      <Field label="Budget (ceiling)" testId="project-detail-ceiling">
        {formatBudget(a.monthly_budget, a.budget_period, 'No ceiling')}
      </Field>
      <Field label="At the ceiling">{a.enforcement === 'hard_block' ? 'Block requests' : 'Alert only'}</Field>
      <Field label="Default member allocation">{formatBudget(a.default_member_allocation, a.budget_period, 'No limit')}</Field>
      {a.external_id && <Field label="External ID">{a.external_id}</Field>}
      <Grid item xs={12}>
        <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
          Description
        </Typography>
        <Typography variant="bodyLargeDefault" component="div">
          {a.description || '—'}
        </Typography>
      </Grid>
      <Field label="Project Leads" testId="project-detail-leads">
        {list(PROJECT_ROLES.LEAD)}
      </Field>
      <Field label="Project Coordinators" testId="project-detail-coordinators">
        {list(PROJECT_ROLES.COORDINATOR)}
      </Field>
    </Grid>
  );
};

export default ProjectDetailsTab;
