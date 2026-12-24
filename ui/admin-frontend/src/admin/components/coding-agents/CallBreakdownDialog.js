import React, { useCallback, useMemo } from "react";
import { Alert, Button, CircularProgress, Dialog, DialogActions, DialogContent, DialogTitle, Typography } from "@mui/material";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { codingSessionService } from "../../services/codingSessionService";
import { ESTIMATED_TEXT, classifiedText, commonTaxonomy, groupUsage } from "./ledgerUsage";
import UsageTable, { CATEGORY_AND_TOOL } from "./UsageTable";
import { apiError, formatTime } from "./format";

const NONE = [];

const Content = ({ sessionId, call }) => {
  const load = useCallback(() => codingSessionService.callBreakdown(sessionId, call.id), [sessionId, call.id]);
  const { data, error, reload } = useLoaded(load);
  const usage = data?.usage || NONE;
  const rows = useMemo(() => groupUsage(usage, true), [usage]);
  const taxonomy = commonTaxonomy(rows);
  const classified = { field: "classified_by", headerName: "Classified by", renderCell: (r) => classifiedText(r, !taxonomy) };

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
        {apiError(error, "Could not load the breakdown.")}
      </Alert>
    );
  }
  if (!data) return <CircularProgress size={24} aria-label="Loading the breakdown" />;
  if (data.raw_expired_on) {
    return (
      <Alert severity="info">
        The details of this session&apos;s calls were deleted from {data.raw_expired_on} on, so there is no breakdown of a single call.
        That of the session is kept.
      </Alert>
    );
  }
  if (!data.covered) {
    return <Alert severity="info">The context ledger does not cover this call, so what its context was made of is not known.</Alert>;
  }
  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        “Sent again” is the cost of content that an earlier call already had.{" "}
        {rows.some((r) => r.apportioned_tokens > 0) && ESTIMATED_TEXT}
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        {taxonomy && `Taxonomy: ${taxonomy}. `}
        {rows.some((r) => r.classified_by?.some((c) => c.source === "cache")) &&
          "“Reused answer” is an earlier answer of the classifier model about the same content."}
      </Typography>
      <UsageTable rows={rows} first={[...CATEGORY_AND_TOOL, classified]} ariaLabel="Context of the call" />
    </>
  );
};

/** What the context of one call was made of. Loaded when it opens. call.time may be missing. */
const CallBreakdownDialog = ({ sessionId, call, onClose }) => (
  <Dialog open onClose={onClose} maxWidth="lg" fullWidth aria-labelledby="call-breakdown-title">
    <DialogTitle id="call-breakdown-title">
      {call.time ? `Context cost of the call at ${formatTime(call.time)}` : `Context cost of call ${call.id}`}
    </DialogTitle>
    <DialogContent>
      <Content sessionId={sessionId} call={call} />
    </DialogContent>
    <DialogActions>
      <Button onClick={onClose}>Close</Button>
    </DialogActions>
  </Dialog>
);

export default CallBreakdownDialog;
