import React, { useCallback, useEffect, useState } from 'react';
import { Alert, Box, CircularProgress, FormControlLabel, Switch, Typography } from '@mui/material';
import { ContentBox, PrimaryButton, TitleBox } from '../../styles/sharedStyles';
import Section from '../../components/common/Section';
import EnterpriseFeatureBadge from '../../components/common/EnterpriseFeatureBadge';
import ProjectEdgeWarnings from '../../components/projects/ProjectEdgeWarnings';
import { usePermissions } from '../../context/PermissionsContext';
import { P } from '../../rbac/permissions';
import { getOlderProjectEdges, getProjectSettings, updateProjectSettings } from '../../services/projectSettingsService';
import { isEnterpriseFeature } from '../../utils/apiErrors';

const SAVED_TEXT = 'Saved. Edge gateways get it on their next configuration push.';

/**
 * Settings > Projects (DESIGN sections 9 and 12): personal keys (off by
 * default) and require project. Global configuration: reading needs
 * projects read and changing projects write, both granted globally. Edge
 * gateways that refuse personal keys are listed above the settings.
 */
const ProjectSettings = () => {
  const { can } = usePermissions();
  const canWrite = can(P.PROJECTS_WRITE);
  const [stored, setStored] = useState(null);
  const [form, setForm] = useState({ personal_keys_enabled: false, require_project: false });
  const [edges, setEdges] = useState({ older: [], withoutPersonalKeys: [] });
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const [saving, setSaving] = useState(false);
  const [enterprise, setEnterprise] = useState(true);

  const load = useCallback(async () => {
    try {
      const s = await getProjectSettings();
      setStored(s);
      setForm({ personal_keys_enabled: Boolean(s.personal_keys_enabled), require_project: Boolean(s.require_project) });
      setError('');
    } catch (err) {
      if (isEnterpriseFeature(err)) setEnterprise(false);
      else setError(err.message || 'Failed to load the project settings');
      return;
    }
    // The warning is an extra: the settings stand without it.
    getOlderProjectEdges()
      .then(setEdges)
      .catch(() => setEdges({ older: [], withoutPersonalKeys: [] }));
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  if (!enterprise) {
    return (
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Projects</Typography>
        </TitleBox>
        <ContentBox>
          <EnterpriseFeatureBadge feature="Projects" />
        </ContentBox>
      </>
    );
  }

  const dirty =
    stored &&
    (form.personal_keys_enabled !== Boolean(stored.personal_keys_enabled) ||
      form.require_project !== Boolean(stored.require_project));

  const save = async () => {
    setSaving(true);
    try {
      const s = await updateProjectSettings(form);
      setStored(s);
      setForm({ personal_keys_enabled: Boolean(s.personal_keys_enabled), require_project: Boolean(s.require_project) });
      setMessage({ severity: 'success', text: SAVED_TEXT });
    } catch (err) {
      setMessage({ severity: 'error', text: err.message || 'The settings were refused' });
    } finally {
      setSaving(false);
    }
  };

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Projects</Typography>
      </TitleBox>
      <ContentBox data-testid="project-settings-page">
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        {message && (
          <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)} data-testid="project-settings-saved">
            {message.text}
          </Alert>
        )}
        <ProjectEdgeWarnings older={edges.older} withoutPersonalKeys={edges.withoutPersonalKeys} />
        {!stored && !error && <CircularProgress size={24} />}
        {stored && (
          <Section title="Project settings" description="These apply to every project and every edge gateway.">
            <Box sx={{ px: 2, pb: 2 }}>
              {!canWrite && (
                <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }} data-testid="project-settings-page-readonly">
                  Changing these needs the projects write permission granted globally.
                </Typography>
              )}
              <FormControlLabel
                control={
                  <Switch
                    checked={form.personal_keys_enabled}
                    onChange={(e) => setForm({ ...form, personal_keys_enabled: e.target.checked })}
                    disabled={!canWrite}
                    inputProps={{ 'data-testid': 'setting-personal-keys' }}
                  />
                }
                label="Personal keys"
              />
              <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2, ml: 6 }}>
                A user with two or more active project memberships may create one personal key and choose the project of
                each request with the X-Tyk-Project header. Turning this off suspends every personal key; turning it on
                again resumes them.
              </Typography>
              <FormControlLabel
                control={
                  <Switch
                    checked={form.require_project}
                    onChange={(e) => setForm({ ...form, require_project: e.target.checked })}
                    disabled={!canWrite}
                    inputProps={{ 'data-testid': 'setting-require-project' }}
                  />
                }
                label="Require a project"
              />
              <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2, ml: 6 }}>
                Requests of ordinary Apps that are not charged to a project are refused, and such Apps cannot be created or
                approved without one. Member Apps and Apps charged to a project are not affected.
              </Typography>
              {canWrite && (
                <PrimaryButton variant="contained" onClick={save} disabled={!dirty || saving} data-testid="project-settings-save">
                  Save
                </PrimaryButton>
              )}
            </Box>
          </Section>
        )}
      </ContentBox>
    </>
  );
};

export default ProjectSettings;
