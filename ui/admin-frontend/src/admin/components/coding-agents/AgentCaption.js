import React from "react";
import { Box, Tooltip, Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { SOURCE_LABELS, VERSION_FLAG_LABELS } from "./format";

// The start of a checksum such as sha256:2d71..., as the policy's page shows it.
const shortChecksum = (checksum) => checksum.replace(/^[a-z0-9]+:/i, "").slice(0, 12);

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
    <Box sx={{ mt: 0.5, overflowWrap: "anywhere" }} data-testid="agent-caption">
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
          {checksum && (
            <>
              {" "}
              <Tooltip title={`Policy checksum: ${checksum}`} describeChild>
                <Box component="span" tabIndex={0} sx={{ fontFamily: "monospace" }}>
                  {shortChecksum(checksum)}
                </Box>
              </Tooltip>
            </>
          )}
        </Typography>
      )}
    </Box>
  );
};

export default AgentCaption;
