import React, { useMemo } from 'react';
import { Alert, Grid } from '@mui/material';
import RelationshipPicker from '../common/relationship-picker';
import { formatPrivacyLevel } from '../common/privacy/privacyLevels';
import { ASSET_TYPES } from '../../services/projectsService';

/** The asset types in the order the picker shows them, with their labels. */
export const ASSET_SECTIONS = [
  { type: ASSET_TYPES.LLM, label: 'Model providers', item: 'model provider' },
  { type: ASSET_TYPES.MODEL_ROUTER, label: 'Model routers', item: 'model router' },
  { type: ASSET_TYPES.SEMANTIC_ROUTER, label: 'Semantic routers', item: 'semantic router' },
  { type: ASSET_TYPES.DATASOURCE, label: 'Data sources', item: 'data source' },
  { type: ASSET_TYPES.TOOL, label: 'Tools', item: 'tool' },
  { type: ASSET_TYPES.MCP_SERVER, label: 'MCP servers', item: 'MCP server' },
  { type: ASSET_TYPES.PLUGIN_RESOURCE, label: 'Plugin resources', item: 'plugin resource' },
];

export const assetTypeLabel = (type) => ASSET_SECTIONS.find((s) => s.type === type)?.item || type;

/** The left_out reasons of an asset member Apps do not get, in words. */
const LEFT_OUT_REASONS = { chat_only: 'chat only: REST and MCP access are off' };

/** One line naming the assets member Apps do not get, or '' when none. */
export const leftOutSummary = (assets) => {
  const list = (assets || []).filter((a) => a.left_out);
  if (list.length === 0) return '';
  const names = list.map((a) => `${a.name || a.id} (${LEFT_OUT_REASONS[a.left_out] || a.left_out})`);
  return `Member Apps do not get ${names.join(', ')}.`;
};

const privacyCaption = (item) =>
  item?.privacy_score !== null && item?.privacy_score !== undefined && item.privacy_score > 0
    ? `Privacy: ${formatPrivacyLevel(item.privacy_score)}`
    : undefined;

/**
 * ProjectAssetPicker edits a project's asset set: one picker per asset type.
 * `value` is [{ type, id, name }] and `onChange` gets the whole new set. A
 * type is shown when it has options or the set holds some of it, so an
 * asset outside the options (a Lead's non-entitled asset, a deleted one)
 * still shows and can be removed. `error` is the server's refusal (a
 * privacy mismatch names the asset), shown above the pickers.
 */
const ProjectAssetPicker = ({ value = [], onChange, options = {}, loading = false, disabled = false, error = '', entitledOnly = false }) => {
  const byType = useMemo(() => {
    const out = {};
    value.forEach((a) => {
      (out[a.type] = out[a.type] || []).push(a);
    });
    return out;
  }, [value]);

  const setType = (type) => (items) => {
    const rest = value.filter((a) => a.type !== type);
    onChange([...rest, ...items.map((i) => ({ type, id: String(i.id), name: i.name }))]);
  };

  return (
    <Grid container spacing={2} data-testid="project-asset-picker">
      {error && (
        <Grid item xs={12}>
          <Alert severity="error" data-testid="project-asset-error">
            {error}
          </Alert>
        </Grid>
      )}
      {entitledOnly && (
        <Grid item xs={12}>
          <Alert severity="info" data-testid="project-asset-entitled-note">
            As a Project Lead you can add the assets you could use in an App of your own, and remove any asset.
          </Alert>
        </Grid>
      )}
      {ASSET_SECTIONS.map(({ type, label, item }) => {
        const opts = options[type] || [];
        const selected = (byType[type] || []).map((a) => {
          const found = opts.find((o) => o.id === String(a.id));
          return found || { id: String(a.id), name: a.name || String(a.id) };
        });
        if (opts.length === 0 && selected.length === 0) return null;
        return (
          <Grid item xs={12} key={type} data-testid={`project-assets-${type}`}>
            <RelationshipPicker
              label={label}
              itemLabel={item}
              value={selected}
              onChange={setType(type)}
              options={opts}
              loading={loading}
              disabled={disabled}
              getOptionLabel={(o) => o?.name ?? String(o?.id ?? '')}
              getOptionSecondary={privacyCaption}
            />
          </Grid>
        );
      })}
    </Grid>
  );
};

export default ProjectAssetPicker;
