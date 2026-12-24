import React, { useEffect, useState } from 'react';
import { Alert, Box, Divider, Grid, TextField, Typography } from '@mui/material';
import { DangerOutlineButton, PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ConfirmationDialog from '../common/ConfirmationDialog';
import ProjectAgentTypesSection from './ProjectAgentTypesSection';
import ProjectRolesField from './ProjectRolesField';
import { validateDetails } from './projectFormat';
import {
  archiveProject,
  deleteProject,
  setProjectRoles,
  unarchiveProject,
  updateProject,
} from '../../services/projectsService';

/**
 * The project's Settings tab (administrators: projects write in its
 * Workspace): rename, budget code, description, expected agent types, Leads and Coordinators,
 * archive or unarchive, and delete (projects delete; refused once the
 * project has spend history: archive it instead). Leads and Coordinators
 * see why they cannot change these.
 */
const ProjectSettingsTab = ({ project, roles = [], admin = false, canDelete = false, onChanged, onDeleted }) => {
  const a = project?.attributes || {};
  const [form, setForm] = useState({ name: a.name || '', budget_code: a.budget_code || '', description: a.description || '' });
  const [errors, setErrors] = useState({});
  const [roleDraft, setRoleDraft] = useState(roles);
  const [message, setMessage] = useState(null);
  const [confirm, setConfirm] = useState(null);
  const archived = a.status === 'archived';

  useEffect(() => setRoleDraft(roles), [roles]);
  useEffect(() => {
    setForm({ name: a.name || '', budget_code: a.budget_code || '', description: a.description || '' });
  }, [a.name, a.budget_code, a.description]);

  if (!admin) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-settings-readonly">
        Only administrators rename a project, change its budget code, assign its Leads and Coordinators, or archive it.
      </Typography>
    );
  }

  const run = async (fn, ok) => {
    try {
      await fn();
      setMessage({ severity: 'success', text: ok });
      if (onChanged) onChanged();
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The change was refused' });
    }
  };

  const saveDetails = () => {
    const errs = validateDetails(form);
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    run(
      () => updateProject(project.id, { name: form.name.trim(), budget_code: form.budget_code.trim(), description: form.description }),
      'Project updated'
    );
  };

  const doConfirmed = async () => {
    const kind = confirm;
    setConfirm(null);
    if (kind === 'delete') {
      try {
        await deleteProject(project.id);
        if (onDeleted) onDeleted();
      } catch (err) {
        setMessage({ severity: 'error', text: err.message || 'The project could not be deleted' });
      }
      return;
    }
    if (kind === 'archive') await run(() => archiveProject(project.id), 'Project archived');
    if (kind === 'unarchive') await run(() => unarchiveProject(project.id), 'Project unarchived');
  };

  return (
    <Box data-testid="project-settings-tab">
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="project-settings-message">
          {message.text}
        </Alert>
      )}
      <Grid container spacing={3}>
        <Grid item xs={12} md={6}>
          <TextField
            fullWidth
            label="Name"
            value={form.name}
            onChange={(e) => setForm({ ...form, name: e.target.value })}
            error={Boolean(errors.name)}
            helperText={errors.name}
            inputProps={{ 'data-testid': 'settings-name' }}
          />
        </Grid>
        <Grid item xs={12} md={6}>
          <TextField
            fullWidth
            label="Budget code"
            value={form.budget_code}
            onChange={(e) => setForm({ ...form, budget_code: e.target.value })}
            error={Boolean(errors.budget_code)}
            helperText={errors.budget_code || 'Spend already recorded keeps the code it was recorded with.'}
            inputProps={{ 'data-testid': 'settings-budget-code' }}
          />
        </Grid>
        <Grid item xs={12}>
          <TextField
            fullWidth
            multiline
            rows={3}
            label="Description"
            value={form.description}
            onChange={(e) => setForm({ ...form, description: e.target.value })}
          />
        </Grid>
        <Grid item xs={12}>
          <PrimaryButton variant="contained" onClick={saveDetails} data-testid="settings-save-details">
            Save
          </PrimaryButton>
        </Grid>
      </Grid>

      <Divider sx={{ my: 4 }} />
      <ProjectAgentTypesSection project={project} onSave={(change) => run(() => updateProject(project.id, change), 'Agent types saved')} />

      <Divider sx={{ my: 4 }} />
      <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
        Leads and Coordinators
      </Typography>
      <ProjectRolesField value={roleDraft} onChange={setRoleDraft} />
      <PrimaryButton
        variant="contained"
        sx={{ mt: 2 }}
        onClick={() => run(() => setProjectRoles(project.id, roleDraft), 'Leads and Coordinators saved')}
        data-testid="settings-save-roles"
      >
        Save roles
      </PrimaryButton>

      <Divider sx={{ my: 4 }} />
      <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
        Archive or delete
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
        Archiving refuses the members&apos; and personal keys&apos; requests for this project and keeps its history and reports.
        Only a project with no spend can be deleted.
      </Typography>
      <Box display="flex" gap={2}>
        {archived ? (
          <SecondaryOutlineButton onClick={() => setConfirm('unarchive')} data-testid="unarchive-project">
            Unarchive
          </SecondaryOutlineButton>
        ) : (
          <SecondaryOutlineButton onClick={() => setConfirm('archive')} data-testid="archive-project">
            Archive
          </SecondaryOutlineButton>
        )}
        {canDelete && (
          <DangerOutlineButton onClick={() => setConfirm('delete')} data-testid="delete-project">
            Delete
          </DangerOutlineButton>
        )}
      </Box>
      <ConfirmationDialog
        open={Boolean(confirm)}
        title={confirm === 'delete' ? 'Delete project' : confirm === 'archive' ? 'Archive project' : 'Unarchive project'}
        message={
          confirm === 'delete'
            ? `Delete "${a.name}"? This cannot be undone. A project with spend history cannot be deleted; archive it instead.`
            : confirm === 'archive'
              ? `Archive "${a.name}"? Its members' keys stop working for it until it is unarchived.`
              : `Unarchive "${a.name}"? Its members' keys work again.`
        }
        buttonLabel={confirm === 'delete' ? 'Delete project' : confirm === 'archive' ? 'Archive' : 'Unarchive'}
        onConfirm={doConfirmed}
        onCancel={() => setConfirm(null)}
      />
    </Box>
  );
};

export default ProjectSettingsTab;
