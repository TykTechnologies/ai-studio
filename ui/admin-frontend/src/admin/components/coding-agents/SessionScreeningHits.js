import React, { useCallback, useMemo, useRef, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Button, Chip, Link, Typography } from "@mui/material";
import DataTable from "../common/DataTable";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { complianceEventPath } from "../agent-tracing/ComplianceEventLink";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { codingSessionService } from "../../services/codingSessionService";
import { apiError, formatTime } from "./format";
import { callPath } from "./InsightTable";

const SEVERITY_COLORS = { critical: "error", warning: "warning", info: "info" };

/** What filters and guardrails flagged in a session. Needs compliance:read. */
const SessionScreeningHits = ({ id }) => {
  const [{ page, size }, setPaging] = useState({ page: 1, size: 25 });
  const load = useCallback(() => codingSessionService.screeningHits(id, { page, page_size: size }), [id, page, size]);
  const { data, error, reload } = useLoaded(load);
  // One event can be about the results of several tool calls.
  const rows = useMemo(() => (data?.data || []).map((h, i) => ({ ...h, key: `${page}-${i}` })), [data, page]);
  // The page controls stay while another page loads.
  const lastTotal = useRef(0);
  if (data) lastTotal.current = data.meta?.total_count || 0;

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
        {apiError(error, "Could not load the screening hits.")}
      </Alert>
    );
  }

  const columns = [
    {
      field: "last_at",
      headerName: "Last flagged",
      renderCell: (h) => (
        <>
          {formatTime(h.last_at)}
          {h.requests > 1 && (
            <Typography variant="caption" color="text.secondary" component="div">
              First {formatTime(h.first_at)}
            </Typography>
          )}
        </>
      ),
    },
    {
      field: "filter",
      headerName: "Filter",
      sx: { wordBreak: "break-word" },
      renderCell: (h) => (
        <>
          {h.filter || "–"}
          <Typography variant="caption" color="text.secondary" component="div">
            {h.event_type}
          </Typography>
        </>
      ),
    },
    {
      field: "severity",
      headerName: "Severity",
      renderCell: (h) => (h.severity ? <Chip size="small" label={h.severity} color={SEVERITY_COLORS[h.severity] || "default"} /> : "–"),
    },
    { field: "action", headerName: "Action", renderCell: (h) => h.action || "–" },
    {
      field: "tool",
      headerName: "Tool",
      sx: { wordBreak: "break-all" },
      renderCell: (h) => (
        <>
          {h.tool_call?.call_id ? (
            <Link component={RouterLink} to={callPath(id, h.tool_call.call_id)}>
              {h.tool || "Unknown"}
            </Link>
          ) : (
            h.tool || "–"
          )}
          {h.tool_call && (
            <Typography variant="caption" color="text.secondary" component="div">
              {[
                h.tool_call.mcp_server && `MCP server ${h.tool_call.mcp_server}`,
                h.tool_call.sub_agent && "Sub-agent",
                `Result sent ${formatTime(h.tool_call.time)}`,
              ]
                .filter(Boolean)
                .join(" · ")}
            </Typography>
          )}
        </>
      ),
    },
    { field: "requests", headerName: "Requests", align: "right", renderCell: (h) => formatTokens(h.requests) },
    {
      field: "event",
      headerName: "Event",
      renderCell: (h) => (
        <Link component={RouterLink} to={complianceEventPath(h.event_id)}>
          View event
        </Link>
      ),
    },
  ];

  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        What filters and guardrails flagged in this session, without the sub-agent sessions it started. An agent sends its
        whole context with every call, so the same finding is flagged again in later requests: it is one hit. A script
        filter&apos;s events are only here if the script writes the request ID to their metadata.
      </Typography>
      {data?.truncated && (
        <Alert severity="info" sx={{ mb: 2 }}>
          This session has so many compliance events that the oldest are left out.
        </Alert>
      )}
      {data?.raw_expired_on && (
        <Alert severity="info" sx={{ mb: 2 }}>
          The details of this session&apos;s calls were deleted from {data.raw_expired_on} on, so the tool call of a hit can no
          longer be told.
        </Alert>
      )}
      <DataTable
        ariaLabel="Screening hits"
        columns={columns}
        data={rows}
        loading={!data}
        emptyMessage="Nothing was flagged in this session"
        pagination={{
          page,
          pageSize: size,
          totalPages: Math.ceil(lastTotal.current / size),
          onPageChange: (_, p) => setPaging({ page: p, size }),
          onPageSizeChange: (e) => setPaging({ page: 1, size: e.target.value }),
        }}
      />
    </>
  );
};

export default SessionScreeningHits;
