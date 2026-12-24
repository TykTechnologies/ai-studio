import React, { useCallback, useMemo, useState } from "react";
import { Alert, CircularProgress, FormControlLabel, Switch, Typography } from "@mui/material";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { codingSessionService } from "../../services/codingSessionService";
import { ESTIMATED_TEXT, coverageText, groupUsage } from "./ledgerUsage";
import SessionTurns from "./SessionTurns";
import UsageTable from "./UsageTable";
import { apiError, formatTime } from "./format";

const NONE = [];

/** What a session's context was made of and what it cost, by category. */
const SessionBreakdown = ({ id }) => {
  const load = useCallback(() => codingSessionService.breakdown(id), [id]);
  const { data, error } = useLoaded(load);
  const [byTool, setByTool] = useState(false);
  const usage = data?.usage || NONE;
  const rows = useMemo(() => groupUsage(usage, byTool), [usage, byTool]);

  if (error) return <Alert severity="error">{apiError(error, "Could not load the breakdown.")}</Alert>;
  if (!data) return <CircularProgress size={24} aria-label="Loading the breakdown" />;
  if (!data.covered_calls) {
    return (
      <Alert severity="info">
        {data.updated_at
          ? "The context ledger covers none of this session's calls, so there is no breakdown."
          : "There is no breakdown of this session. One is computed a few minutes after a call that the context ledger covers."}
      </Alert>
    );
  }

  const estimated = rows.some((r) => r.apportioned_tokens > 0);
  const coverage = coverageText(data);

  return (
    <>
      {coverage && (
        <Alert severity="info" sx={{ mb: 2 }}>
          {coverage}
        </Alert>
      )}
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Without the sub-agent sessions it started. An agent sends its whole context with every call: “sent again” is the
        cost of content in the calls after the first one that had it. {estimated && ESTIMATED_TEXT}
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        {data.raw_expired_on
          ? `The details of single calls were deleted from ${data.raw_expired_on} on. This breakdown is kept and no longer changes.`
          : `Computed ${formatTime(data.updated_at)}. New calls are added within minutes.`}
      </Typography>
      <FormControlLabel
        control={<Switch checked={byTool} onChange={(e) => setByTool(e.target.checked)} />}
        label="Show tools"
        sx={{ mb: 1 }}
      />
      <UsageTable rows={rows} byTool={byTool} />
      <SessionTurns id={id} />
    </>
  );
};

export default SessionBreakdown;
