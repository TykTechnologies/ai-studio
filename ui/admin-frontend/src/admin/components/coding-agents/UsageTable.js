import React from "react";
import DataTable from "../common/DataTable";
import { formatBytes } from "../agent-tracing/spanModel";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { formatMoney } from "./format";

const percent = (share) => (share === null ? "–" : share > 0 && share < 0.01 ? "< 1%" : `${Math.round(share * 100)}%`);

const about = (row) => (row.apportioned_tokens > 0 ? "~" : "");
const tokens = (row, field) => (row[field] ? `${about(row)}${formatTokens(row[field])}` : "–");

const CATEGORY = [{ field: "category_name", headerName: "Category" }];
export const CATEGORY_AND_TOOL = [
  ...CATEGORY,
  { field: "tool", headerName: "Tool", sx: { wordBreak: "break-all" }, renderCell: (r) => r.tool || "–" },
];

/** Rows of groupUsage, or of totalsRows with the columns that name them. */
const UsageTable = ({ rows, byTool = false, first = byTool ? CATEGORY_AND_TOOL : CATEGORY, ariaLabel = "Context by category", loading = false }) => {
  const columns = [
    ...first,
    { field: "bytes", headerName: "New content", align: "right", renderCell: (r) => (r.bytes ? formatBytes(r.bytes) : "–") },
    { field: "input_tokens", headerName: "Input tokens", align: "right", renderCell: (r) => tokens(r, "input_tokens") },
    { field: "cache_read_tokens", headerName: "From cache", align: "right", renderCell: (r) => tokens(r, "cache_read_tokens") },
    { field: "output_tokens", headerName: "Output tokens", align: "right", renderCell: (r) => tokens(r, "output_tokens") },
    { field: "cost", headerName: "Cost", align: "right", renderCell: (r) => (r.cost === null ? "Not known" : about(r) + formatMoney(r.cost, r.currency)) },
    {
      field: "carried_cost",
      headerName: "Of that, sent again",
      align: "right",
      renderCell: (r) => (r.carried_tokens ? about(r) + formatMoney(r.carried_cost, r.currency) : "–"),
    },
    { field: "share", headerName: "Share", align: "right", renderCell: (r) => percent(r.share) },
  ];
  return <DataTable ariaLabel={ariaLabel} columns={columns} data={rows} rowKey="key" loading={loading} emptyMessage="Nothing was recorded" />;
};

export default UsageTable;
