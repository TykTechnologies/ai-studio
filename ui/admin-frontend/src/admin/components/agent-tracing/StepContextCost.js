import React, { useEffect, useState } from "react";
import { Alert, Box, Button, CircularProgress, Table, TableBody, TableCell, TableRow, Typography } from "@mui/material";
import { TOOL_CALL_FIGURES } from "../coding-agents/toolCallFigures";
import { ESTIMATED_TEXT } from "../coding-agents/ledgerUsage";
import { apiError, formatTime } from "../coding-agents/format";
import agentTracingService from "../../services/agentTracingService";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";

const TOOL_STEPS = ["inferred_client_tool", "tool_call", "datasource_call"];

const MISSING = {
  no_tool_call_id: "This step has no tool call ID, so its result cannot be found in the context ledger.",
  no_coding_session: "No coding session was found for the model call that asked for this tool, so the context cost of this step is not known.",
  ledger_off: "The context ledger is switched off, so the context cost of this step is not known.",
  not_covered:
    "The context ledger covers none of this coding session's calls, so the context cost of this step is not known. It covers calls through an edge gateway only.",
  no_result: "None of the calls that the context ledger covers has the result of this tool call.",
};
const missingText = ({ missing_reason: reason, raw_expired_on: day }) =>
  reason === "expired"
    ? `The details of this coding session's calls were deleted from ${day} on, so the context cost of this step is no longer known.`
    : MISSING[reason] || "The context cost of this step is not known.";

// The server reads a session's whole ledger for a step, and only few at once. So
// one that is only passed on the way to another is not asked for, and one that is
// left is cancelled.
export const PAUSE_MS = 300;

const Content = ({ spanId, appId }) => {
  const [{ data, error }, setState] = useState({});
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const request = new AbortController();
    const set = (state) => !request.signal.aborted && setState(state);
    setState({});
    const timer = setTimeout(
      () => agentTracingService.getSpanContextCost(spanId, appId, request.signal).then((d) => set({ data: d }), (e) => set({ error: e })),
      PAUSE_MS,
    );
    return () => {
      clearTimeout(timer);
      request.abort();
    };
  }, [spanId, appId, attempt]);

  if (error) {
    return (
      <Alert
        severity={error?.response?.status === 503 ? "info" : "error"}
        action={
          <Button color="inherit" size="small" onClick={() => setAttempt((n) => n + 1)}>
            Try again
          </Button>
        }
      >
        {apiError(error, "Could not load the context cost.")}
      </Alert>
    );
  }
  if (!data) return <CircularProgress size={16} aria-label="Loading the context cost" />;
  if (!data.data.length) {
    return (
      <Typography variant="body2" color="text.secondary">
        {missingText(data)}
      </Typography>
    );
  }
  return (
    <>
      <Typography variant="body2" color="text.secondary">
        What the result of this tool call cost in the coding session. A result is sent again with every later call, until a
        compaction or the end of the session. {data.data.some((t) => t.tokens_estimated) && ESTIMATED_TEXT}
      </Typography>
      {data.data.map((t, i) => (
        <Box key={i} sx={{ mt: 1 }}>
          {data.data.length > 1 && <Typography variant="caption">First sent at {formatTime(t.time)}</Typography>}
          <Table size="small" aria-label={data.data.length > 1 ? `Context cost ${i + 1}` : "Context cost"}>
            <TableBody>
              {TOOL_CALL_FIGURES.map((f) => (
                <TableRow key={f.field}>
                  <TableCell component="th" scope="row" sx={{ color: "text.secondary" }}>
                    {f.headerName}
                  </TableCell>
                  <TableCell>{f.renderCell(t)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Box>
      ))}
    </>
  );
};

/** What the result of a tool step cost in context. Nothing for other steps, or without the permission to read analytics. */
const StepContextCost = ({ span, appId }) => {
  const { can } = usePermissions();
  if (!TOOL_STEPS.includes(span.kind) || !appId || !can(P.ANALYTICS_READ)) return null;
  return (
    <Box sx={{ mt: 2 }}>
      <Typography variant="subtitle2" component="h3">
        Context cost
      </Typography>
      <Content key={span.span_id} spanId={span.span_id} appId={appId} />
    </Box>
  );
};

export default StepContextCost;
