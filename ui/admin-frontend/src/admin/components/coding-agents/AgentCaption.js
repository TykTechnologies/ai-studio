import React from "react";
import { Box, Tooltip, Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { SOURCE_LABELS, TYPE_MISMATCH_LABELS, VERSION_FLAG_LABELS } from "./format";

/**
 * A proxy log row's agent type, version, where the type came from, session and
 * managed policy (its checksum on hover), under its timestamp. A version the
 * catalog does not accept, a type the project does not expect (or none) and a
 * policy that was not verified are marked.
 * Nothing for a row without them.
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
  const mismatch = attributes?.agent_type_mismatch;
  if (!type && !session && !policy && !flag && !mismatch) return null;
  return (
    <Box sx={{ mt: 0.5, overflowWrap: "anywhere" }} data-testid="agent-caption">
      {type && (
        <Typography variant="caption" color="text.secondary" component="div">
          Agent type: {[type, version].filter(Boolean).join(" ")}
          {source && ` (${(SOURCE_LABELS[source] || source).toLowerCase()})`}
        </Typography>
      )}
      {mismatch && (
        <Typography variant="caption" color="warning.main" component="div">
          {TYPE_MISMATCH_LABELS[mismatch] || mismatch}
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
        <Tooltip title={checksum ? `Policy checksum: ${checksum}` : ""} describeChild>
          <Typography
            variant="caption"
            color="text.secondary"
            component="div"
            tabIndex={checksum ? 0 : undefined}
            data-testid="agent-policy"
          >
            Policy: {policy}
            {policyVersion && ` v${policyVersion}`}
            {verification === "verified" ? " (verified)" : <> <Unverified verification={verification} /></>}
          </Typography>
        </Tooltip>
      )}
    </Box>
  );
};

export default AgentCaption;
