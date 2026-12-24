import React from 'react';
import { Alert, Box, Chip, Dialog, DialogActions, DialogContent, DialogTitle, Typography } from '@mui/material';
import { PrimaryButton, SecondaryOutlineButton } from '../../styles/sharedStyles';
import { assetTypeLabel, leftOutSummary } from './ProjectAssetPicker';

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

/** The sentence the dialog leads with, for the impact preview. */
export const impactSummary = (impact) => {
  if (!impact) return '';
  const apps = plural(impact.member_apps || 0, 'member App');
  const edge = impact.edge_apps || 0;
  if (edge === 0) return `This change updates ${apps} now.`;
  const ns = (impact.namespaces || []).map((n) => (n === '' ? 'global' : n));
  return `This change updates ${apps} now; ${edge} of them reach edge gateways${
    ns.length ? ` in ${ns.join(', ')}` : ''
  }, which show Pending until an administrator pushes.`;
};

const AssetChips = ({ title, list, color, testId }) =>
  list && list.length > 0 ? (
    <Box sx={{ mt: 2 }} data-testid={testId}>
      <Typography variant="bodyMediumSemiBold">{title}</Typography>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, mt: 1 }}>
        {list.map((a) => (
          <Chip key={`${a.type}:${a.id}`} size="small" color={color} label={`${a.name || a.id} (${assetTypeLabel(a.type)})`} />
        ))}
      </Box>
    </Box>
  ) : null;

/**
 * AssetImpactDialog shows the preview of an asset change (POST
 * /projects/:id/assets/impact) before it is applied: how many member Apps it
 * updates, those that reach edges and their namespaces, and the assets added
 * and removed. Nothing is pushed to edges automatically.
 */
const AssetImpactDialog = ({ open, impact, onConfirm, onCancel, saving = false }) => (
  <Dialog open={open} onClose={onCancel} maxWidth="sm" fullWidth data-testid="asset-impact-dialog">
    <DialogTitle>Apply the asset change?</DialogTitle>
    <DialogContent>
      <Typography variant="bodyLargeDefault" data-testid="asset-impact-summary">
        {impactSummary(impact)}
      </Typography>
      <AssetChips title="Added" list={impact?.added} color="success" testId="asset-impact-added" />
      {leftOutSummary(impact?.added) && (
        <Alert severity="warning" sx={{ mt: 2 }} data-testid="asset-impact-left-out">
          {leftOutSummary(impact.added)}
        </Alert>
      )}
      <AssetChips title="Removed" list={impact?.removed} color="error" testId="asset-impact-removed" />
    </DialogContent>
    <DialogActions>
      <SecondaryOutlineButton onClick={onCancel}>Cancel</SecondaryOutlineButton>
      <PrimaryButton variant="contained" onClick={onConfirm} disabled={saving} data-testid="asset-impact-confirm">
        Apply to member Apps
      </PrimaryButton>
    </DialogActions>
  </Dialog>
);

export default AssetImpactDialog;
