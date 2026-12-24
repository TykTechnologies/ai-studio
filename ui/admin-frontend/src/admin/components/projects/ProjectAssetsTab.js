import React, { useCallback, useEffect, useState } from 'react';
import { Link as RouterLink } from 'react-router-dom';
import { Alert, Box, Chip, Link, Typography } from '@mui/material';
import { PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import ProjectAssetPicker, { ASSET_SECTIONS, leftOutSummary } from './ProjectAssetPicker';
import AssetImpactDialog from './AssetImpactDialog';
import useProjectAssetOptions from './useProjectAssetOptions';
import {
  getProjectAssets,
  getProjectPendingPush,
  previewProjectAssets,
  setProjectAssets,
} from '../../services/projectsService';

/**
 * The project's Assets tab (DESIGN sections 6 and 12): the asset set every
 * member App holds. Administrators and Project Leads edit it (a Lead adds
 * only assets they are entitled to); Coordinators read it. A change is
 * previewed first (member Apps it updates, those on edges), then applied
 * to every member App at once. Edges get it on the next push, linked from
 * here while the project's Apps wait for one.
 */
const ProjectAssetsTab = ({ projectId, canEdit = false, entitledOnly = false, archived = false }) => {
  const [assets, setAssets] = useState([]);
  const [draft, setDraft] = useState(null);
  const [error, setError] = useState('');
  const [draftError, setDraftError] = useState('');
  const [impact, setImpact] = useState(null);
  const [saving, setSaving] = useState(false);
  const [pending, setPending] = useState(null);
  const [notice, setNotice] = useState('');
  const editing = draft !== null;
  const { options, loading } = useProjectAssetOptions({ entitledOnly, enabled: editing });

  const loadPending = useCallback(() => {
    getProjectPendingPush(projectId)
      .then(setPending)
      .catch(() => setPending(null));
  }, [projectId]);

  useEffect(() => {
    getProjectAssets(projectId)
      .then(setAssets)
      .catch((err) => setError(err.message || 'Failed to load the assets'));
    loadPending();
  }, [projectId, loadPending]);

  const preview = async () => {
    setDraftError('');
    try {
      setImpact(await previewProjectAssets(projectId, draft));
    } catch (err) {
      setDraftError(err.message || 'This asset set is refused');
    }
  };

  const apply = async () => {
    setSaving(true);
    try {
      const saved = await setProjectAssets(projectId, draft);
      setAssets(saved);
      setDraft(null);
      setImpact(null);
      setNotice('Assets updated on every member App.');
      loadPending();
    } catch (err) {
      setImpact(null);
      setDraftError(err.message || 'This asset set is refused');
    } finally {
      setSaving(false);
    }
  };

  const pendingApps = pending?.apps?.length || 0;

  return (
    <Box data-testid="project-assets-tab">
      {error && <Alert severity="error">{error}</Alert>}
      {notice && (
        <Alert severity="success" sx={{ mb: 2 }} onClose={() => setNotice('')}>
          {notice}
        </Alert>
      )}
      {pendingApps > 0 && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="project-pending-push">
          {pendingApps} of this project&apos;s Apps wait for a push to edge gateways
          {pending.namespaces?.length ? ` (${pending.namespaces.map((n) => n || 'global').join(', ')})` : ''}.{' '}
          <Link component={RouterLink} to="/admin/edge-gateways" data-testid="project-pending-push-link">
            Review and push
          </Link>
        </Alert>
      )}
      {!editing && (
        <>
          {assets.length === 0 && !error && (
            <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="project-assets-empty">
              No assets yet: member Apps can call nothing.
            </Typography>
          )}
          {leftOutSummary(assets) && (
            <Alert severity="warning" sx={{ mb: 2 }} data-testid="project-assets-left-out">
              {leftOutSummary(assets)}
            </Alert>
          )}
          {ASSET_SECTIONS.map(({ type, label }) => {
            const list = assets.filter((a) => a.type === type);
            if (list.length === 0) return null;
            return (
              <Box key={type} sx={{ mb: 2 }} data-testid={`project-assets-view-${type}`}>
                <Typography variant="bodyMediumSemiBold">{label}</Typography>
                <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, mt: 1 }}>
                  {list.map((a) => (
                    <Chip key={a.id} size="small" label={a.name || a.id} />
                  ))}
                </Box>
              </Box>
            );
          })}
          {canEdit && !archived && (
            <PrimaryButton variant="contained" sx={{ mt: 2 }} onClick={() => setDraft(assets)} data-testid="edit-project-assets">
              Edit assets
            </PrimaryButton>
          )}
          {!canEdit && (
            <Typography variant="bodySmallDefault" color="text.defaultSubdued" sx={{ mt: 2, display: 'block' }} data-testid="project-assets-readonly">
              Read only: administrators and Project Leads change a project&apos;s assets.
            </Typography>
          )}
        </>
      )}
      {editing && (
        <>
          <ProjectAssetPicker
            value={draft}
            onChange={(next) => {
              setDraft(next);
              setDraftError('');
            }}
            options={options}
            loading={loading}
            error={draftError}
            entitledOnly={entitledOnly}
          />
          <Box display="flex" gap={2} mt={3}>
            <SecondaryOutlineButton
              onClick={() => {
                setDraft(null);
                setDraftError('');
              }}
            >
              Cancel
            </SecondaryOutlineButton>
            <PrimaryButton variant="contained" onClick={preview} data-testid="preview-project-assets">
              Review change
            </PrimaryButton>
          </Box>
        </>
      )}
      <AssetImpactDialog open={Boolean(impact)} impact={impact} onConfirm={apply} onCancel={() => setImpact(null)} saving={saving} />
    </Box>
  );
};

export default ProjectAssetsTab;
