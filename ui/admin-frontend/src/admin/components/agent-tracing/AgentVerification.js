import React, { useMemo } from "react";
import { Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { useSessionDetail } from "./SessionDetailContext";
import { agentVerifications } from "./agentVerificationModel";

const NOTES = {
  verified: "(verified)",
  partly: "(verified in the loaded steps)",
  unknown: "(verification not known)",
};

/** Each declared agent's verification, by id; see agentVerifications. */
export const useAgentVerifications = () => {
  const { detail, spans, spansComplete } = useSessionDetail();
  return useMemo(() => agentVerifications(detail?.agents, spans, spansComplete), [detail, spans, spansComplete]);
};

/** The mark after a declared agent's name. */
const AgentVerification = ({ value }) =>
  NOTES[value] ? (
    <Typography component="span" variant="caption" color="text.secondary">
      {NOTES[value]}
    </Typography>
  ) : (
    <Unverified verification="declared" />
  );

export default AgentVerification;
