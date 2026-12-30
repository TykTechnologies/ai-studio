import React from "react";
import { Alert, Chip } from "@mui/material";

// Filter modes (models.Filter.Mode). A log-only filter records what it would
// have done and changes nothing.
export const FILTER_MODE_ENFORCE = "enforce";
export const FILTER_MODE_LOG_ONLY = "log_only";

export const isLogOnly = (attributes) => attributes?.mode === FILTER_MODE_LOG_ONLY;

/**
 * Splits a filter's attributes into its own and what the server says about
 * Microgateways that predate log-only mode (some: true, false, or null when it
 * could not be checked).
 */
export const splitOlderEdges = ({
  some_edges_without_log_only_filters: some = null,
  edges_without_log_only_filters: edges = [],
  ...own
}) => ({ own, olderEdges: { some, edges } });

export const olderEdgesText = ({ some, edges }) => {
  const effect = "While one is connected, no Microgateway in its namespace runs this filter";
  if (!some) {
    return `Could not check whether every connected Microgateway supports log-only filters. ${effect}.`;
  }
  if (edges.length === 0) {
    return `Some connected Microgateways are too old for log-only filters. ${effect}. Ask an administrator to upgrade them.`;
  }
  return `These Microgateways are too old for log-only filters: ${edges
    .map((e) => e.edge_id)
    .join(", ")}. ${effect}. Upgrade them to run it there.`;
};

export const LogOnlyOlderEdges = ({ olderEdges }) =>
  olderEdges.some === false ? null : (
    <Alert severity="warning" data-testid="filter-older-edges">
      {olderEdgesText(olderEdges)}
    </Alert>
  );

export const LogOnlyBadge = ({ attributes }) =>
  isLogOnly(attributes) ? (
    <Chip size="small" color="info" variant="outlined" label="Log-only" sx={{ ml: 1 }} data-testid="filter-log-only-badge" />
  ) : null;
