import { useEffect, useState } from 'react';
import apiClient, { appToolAPI } from '../../utils/apiClient';
import pubClient from '../../utils/pubClient';
import { listAll } from '../../utils/listAll';
import { ASSET_TYPES } from '../../services/projectsService';

/**
 * The assets a project's set may be picked from, by type, each option
 * { id, name, privacy_score }. A plugin resource's id is
 * "<plugin id>:<slug>:<instance id>", as the project stores it.
 *
 * An administrator picks from the admin lists. With entitledOnly (a Project
 * Lead) the options are what the user could use in an App of their own
 * (their portal entitlements: model providers, data sources, tools and
 * plugin resources); routers and MCP servers are not offered, though ones
 * already in the set still show and can be removed. The server applies the
 * same limit (403 project_role_limit).
 */

const rowsOf = (payload) => (Array.isArray(payload) ? payload : payload?.data || []);

const fromJsonApi = (rows) =>
  rowsOf(rows).map((r) => ({
    id: String(r.id),
    name: r.attributes?.name ?? String(r.id),
    privacy_score: r.attributes?.privacy_score ?? null,
  }));

const fromPluginTypes = (types) =>
  rowsOf(types).flatMap((rt) =>
    (rt.instances || [])
      .filter((inst) => inst.access_granted_via_app !== false)
      .map((inst) => ({
        id: `${rt.plugin_id}:${rt.slug}:${inst.id}`,
        name: `${rt.name}: ${inst.name || inst.id}`,
        privacy_score: inst.privacy_score ?? null,
      }))
  );

// A list that fails (not licensed, no permission) offers nothing.
const safe = (promise) => promise.catch(() => []);

const loadAdmin = async () => {
  const [llms, routers, semantic, datasources, tools, mcp, plugins] = await Promise.all([
    safe(listAll(apiClient, '/llms').then((r) => fromJsonApi(r.data))),
    safe(listAll(apiClient, '/model-routers').then((r) => fromJsonApi(r.data))),
    safe(listAll(apiClient, '/semantic-routers').then((r) => fromJsonApi(r.data))),
    safe(listAll(apiClient, '/datasources').then((r) => fromJsonApi(r.data))),
    safe(
      appToolAPI
        .listAvailableTools()
        .then((r) => fromJsonApi(rowsOf(r.data).filter((t) => t.attributes?.app_grantable !== false)))
    ),
    safe(
      apiClient
        // 200 is the MCP server list's largest page.
        .get('/mcp-servers', { params: { page_size: 200 } })
        .then((r) => (r.data?.servers || []).map((s) => ({ id: String(s.id), name: s.name, privacy_score: s.privacy_score ?? null })))
    ),
    safe(pubClient.get('/common/accessible-plugin-resources').then((r) => fromPluginTypes(r.data))),
  ]);
  return {
    [ASSET_TYPES.LLM]: llms,
    [ASSET_TYPES.MODEL_ROUTER]: routers,
    [ASSET_TYPES.SEMANTIC_ROUTER]: semantic,
    [ASSET_TYPES.DATASOURCE]: datasources,
    [ASSET_TYPES.TOOL]: tools,
    [ASSET_TYPES.MCP_SERVER]: mcp,
    [ASSET_TYPES.PLUGIN_RESOURCE]: plugins,
  };
};

const loadEntitled = async () => {
  const [llms, datasources, tools, plugins] = await Promise.all([
    safe(pubClient.get('/common/accessible-llms').then((r) => fromJsonApi(r.data))),
    safe(pubClient.get('/common/accessible-datasources').then((r) => fromJsonApi(r.data))),
    safe(pubClient.get('/common/accessible-tools').then((r) => fromJsonApi(r.data))),
    safe(pubClient.get('/common/accessible-plugin-resources').then((r) => fromPluginTypes(r.data))),
  ]);
  return {
    [ASSET_TYPES.LLM]: llms,
    [ASSET_TYPES.MODEL_ROUTER]: [],
    [ASSET_TYPES.SEMANTIC_ROUTER]: [],
    [ASSET_TYPES.DATASOURCE]: datasources,
    [ASSET_TYPES.TOOL]: tools,
    [ASSET_TYPES.MCP_SERVER]: [],
    [ASSET_TYPES.PLUGIN_RESOURCE]: plugins,
  };
};

/** { options: { [type]: [...] }, loading }. */
const useProjectAssetOptions = ({ entitledOnly = false, enabled = true } = {}) => {
  const [state, setState] = useState({ options: {}, loading: true });
  useEffect(() => {
    if (!enabled) return undefined;
    let live = true;
    setState((s) => ({ ...s, loading: true }));
    (entitledOnly ? loadEntitled() : loadAdmin()).then((options) => {
      if (live) setState({ options, loading: false });
    });
    return () => {
      live = false;
    };
  }, [entitledOnly, enabled]);
  return state;
};

export default useProjectAssetOptions;
