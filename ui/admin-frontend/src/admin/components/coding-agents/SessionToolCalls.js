import React, { useCallback, useMemo, useState } from "react";
import { Alert, Button, Typography } from "@mui/material";
import DataTable from "../common/DataTable";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { formatBytes } from "../agent-tracing/spanModel";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { codingSessionService } from "../../services/codingSessionService";
import { ESTIMATED_TEXT, coverageText } from "./ledgerUsage";
import { apiError, formatMoney, formatTime } from "./format";

const money = (costs, field, estimated) =>
  costs.length ? (estimated ? "~" : "") + costs.map((c) => formatMoney(c[field], c.currency)).join(" + ") : "–";

/** The tool calls of a session by their results, those that cost most first. */
const SessionToolCalls = ({ id }) => {
  const [{ page, size }, setPaging] = useState({ page: 1, size: 25 });
  const load = useCallback(() => codingSessionService.toolCalls(id, { page, page_size: size }), [id, page, size]);
  const { data, error, reload } = useLoaded(load);
  // A tool call has no ID of its own.
  const rows = useMemo(() => (data?.data || []).map((t, i) => ({ ...t, key: `${page}-${i}` })), [data, page]);

  if (error) {
    return (
      <Alert
        severity={error?.response?.status === 503 ? "info" : "error"}
        action={
          <Button color="inherit" size="small" onClick={reload}>
            Try again
          </Button>
        }
      >
        {apiError(error, "Could not load the tool calls.")}
      </Alert>
    );
  }
  if (data?.raw_expired_on) {
    return (
      <Alert severity="info">
        The details of this session&apos;s calls were deleted from {data.raw_expired_on} on, so its tool calls can no longer be
        listed. The context cost by category is kept.
      </Alert>
    );
  }
  if (data && data.covered_calls === 0) {
    return <Alert severity="info">The context ledger covers none of this session&apos;s calls, so its tool calls are not known.</Alert>;
  }

  const about = (t) => (t.tokens_estimated ? "~" : "");
  const columns = [
    { field: "time", headerName: "Time", renderCell: (t) => formatTime(t.time) },
    {
      field: "tool",
      headerName: "Tool",
      sx: { minWidth: 120, overflowWrap: "anywhere" },
      renderCell: (t) => (
        <>
          {t.tool || "Unknown"}
          <Typography variant="caption" color="text.secondary" component="div">
            {[t.mcp_server && `MCP server ${t.mcp_server}`, t.sub_agent && "Sub-agent"].filter(Boolean).join(" · ")}
          </Typography>
        </>
      ),
    },
    { field: "category_name", headerName: "Category" },
    { field: "bytes", headerName: "Result", align: "right", renderCell: (t) => formatBytes(t.bytes) },
    { field: "tokens", headerName: "Tokens", align: "right", renderCell: (t) => about(t) + formatTokens(t.tokens) },
    {
      field: "first_cost",
      headerName: "First cost",
      align: "right",
      // Without the call that first sent it, that cost is not known.
      renderCell: (t) => (t.call_id === null ? "Not known" : money(t.costs, "first_cost", t.tokens_estimated)),
    },
    {
      field: "carried_calls",
      headerName: "Sent again",
      align: "right",
      renderCell: (t) => (t.carried_calls ? `${formatTokens(t.carried_calls)} ${t.carried_calls === 1 ? "call" : "calls"}` : "–"),
    },
    {
      field: "carried_cost",
      headerName: "Cost of that",
      align: "right",
      renderCell: (t) => (t.carried_calls ? money(t.costs, "carried_cost", t.tokens_estimated) : "–"),
    },
  ];
  // Null without the permission to read compliance events.
  if (rows.some((t) => typeof t.screening_hits === "number")) {
    columns.push({
      field: "screening_hits",
      headerName: "Flagged",
      align: "right",
      renderCell: (t) => (t.screening_hits ? `${t.screening_hits} ${t.screening_hits === 1 ? "hit" : "hits"}` : "–"),
    });
  }
  const coverage = data && coverageText(data);

  return (
    <>
      {coverage && (
        <Alert severity="info" sx={{ mb: 2 }}>
          {coverage}
        </Alert>
      )}
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        The tool results that the model got, those that cost most first, without the sub-agent sessions it started. A result
        is sent again with every later call, until a compaction or the end of the session.{" "}
        {rows.some((t) => t.tokens_estimated) && ESTIMATED_TEXT}
      </Typography>
      <DataTable
        ariaLabel="Tool calls"
        columns={columns}
        data={rows}
        loading={!data}
        emptyMessage="No tool results in the calls that the context ledger covers"
        pagination={{
          page,
          pageSize: size,
          totalPages: Math.ceil((data?.meta.total_count || 0) / size),
          onPageChange: (_, p) => setPaging({ page: p, size }),
          onPageSizeChange: (e) => setPaging({ page: 1, size: e.target.value }),
        }}
      />
    </>
  );
};

export default SessionToolCalls;
