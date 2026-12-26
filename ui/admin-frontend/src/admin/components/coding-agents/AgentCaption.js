import React from "react";
import { Box, Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { SOURCE_LABELS, VERSION_FLAG_LABELS } from "./format";

/**
 * A proxy log row's agent type, version, where the type came from, session and
 * managed policy, under its timestamp. A version the catalog does not accept
 * and a policy that was not verified are marked. Nothing for a row without them.
 */
const AgentCaption = ({ attributes }) => {
  const { agent_type_id: type, agent_type_version: version, agent_type_source: source, session_id: session } =
    attributes?.identity || {};
  const {
    managed_policy_id: policy,
    managed_policy_version: policyVersion,
    managed_policy_verification: verification,
    managed_policy_checksum: checksum,
  } = attributes?.identity || {};
  const flag = attributes?.agent_version_flag;
  if (!type && !session && !policy && !flag) return null;
  return (
    <Box sx={{ mt: 0.5, wordBreak: "break-all" }} data-testid="agent-caption">
      {type && (
        <Typography variant="caption" color="text.secondary" component="div">
          Agent type: {[type, version].filter(Boolean).join(" ")}
          {source && ` (${(SOURCE_LABELS[source] || source).toLowerCase()})`}
        </Typography>
      )}
      {flag && (
        <Typography variant="caption" color="warning.main" component="div">
          {VERSION_FLAG_LABELS[flag] || flag}
        </Typography>
      )}
      {session && (
        <Typography variant="caption" color="text.secondary" component="div">
          Session: {session}
        </Typography>
      )}
      {policy && (
        <Typography variant="caption" color="text.secondary" component="div">
          Policy: {policy}
          {policyVersion && ` version ${policyVersion}`}
          {verification === "verified" ? " (verified)" : <> <Unverified verification={verification} /></>}
        </Typography>
      )}
      {policy && checksum && (
        <Typography variant="caption" color="text.secondary" component="div">
          Policy checksum: {checksum}
        </Typography>
      )}
    </Box>
  );
};

export default AgentCaption;
