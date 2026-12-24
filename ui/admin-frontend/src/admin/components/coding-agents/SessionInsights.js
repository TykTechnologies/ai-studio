import React, { useCallback } from "react";
import { Alert, CircularProgress, Typography } from "@mui/material";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { codingSessionService } from "../../services/codingSessionService";
import InsightTable, { WASTE_TEXT } from "./InsightTable";
import { coverageText } from "./ledgerUsage";
import { apiError, formatTime } from "./format";

/** What the rules of the context ledger found in a session. */
const SessionInsights = ({ id }) => {
  const load = useCallback(() => codingSessionService.insights(id), [id]);
  const { data, error } = useLoaded(load);

  if (error) return <Alert severity="error">{apiError(error, "Could not load the insights.")}</Alert>;
  if (!data) return <CircularProgress size={24} aria-label="Loading the insights" />;
  if (!data.updated_at) {
    return (
      <Alert severity="info">
        This session was not looked at. That happens a few minutes after a call that the context ledger covers.
      </Alert>
    );
  }
  if (!data.covered_calls) {
    return <Alert severity="info">The context ledger covers none of this session&apos;s calls, so there is nothing to look at.</Alert>;
  }
  const coverage = coverageText(data);
  return (
    <>
      {coverage && (
        <Alert severity="info" sx={{ mb: 2 }}>
          {coverage}
        </Alert>
      )}
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        What fixed rules found in this session, without the sub-agent sessions it started, those that waste most first.{" "}
        {WASTE_TEXT} Last looked at {formatTime(data.updated_at)}.
      </Typography>
      <InsightTable ariaLabel="Insights" insights={data.data} sessionOf={() => id} emptyMessage="The rules found nothing in the calls that the context ledger covers" />
    </>
  );
};

export default SessionInsights;
