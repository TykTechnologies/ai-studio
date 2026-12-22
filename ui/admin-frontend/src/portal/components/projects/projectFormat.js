import { formatMoney } from "../../utils/currency";

// What a project gives, by asset type, in the portal's words.
export const ASSET_TYPE_LABELS = {
  llm: "Model providers",
  datasource: "Data sources",
  tool: "Tools",
  mcp_server: "MCP servers",
  model_router: "Model routers",
  semantic_router: "Semantic routers",
  plugin_resource: "Resources",
};

// groupAssets lists the assets by type, in the order of ASSET_TYPE_LABELS.
// The assets a member can use: without those member Apps do not get.
export const usableAssets = (assets) => (assets || []).filter((a) => !a.left_out);

export const groupAssets = (assets = []) =>
  Object.entries(ASSET_TYPE_LABELS)
    .map(([type, label]) => ({
      type,
      label,
      items: usableAssets(assets).filter((a) => a.type === type),
    }))
    .filter((g) => g.items.length > 0);

export const assetName = (a) => a.name || `${ASSET_TYPE_LABELS[a.type] || a.type} ${a.id}`;

// An allocation: a figure, or no limit (null).
export const formatAllocation = (value, currency) =>
  value === null || value === undefined ? "No limit" : formatMoney(value, currency);

export const formatDate = (value) => {
  if (!value) return "—";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? "—" : d.toLocaleDateString();
};

export const formatDateTime = (value) => {
  if (!value) return "Never";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? "Never" : d.toLocaleString();
};

// The member's own status in a project, as the portal says it.
export const membershipLabel = (mp) => {
  if (mp?.project?.attributes?.status === "archived") return "Archived";
  if (mp?.status === "suspended") return "Suspended";
  return "Active";
};
