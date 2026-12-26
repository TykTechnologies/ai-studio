import React from "react";
import { Box, Typography } from "@mui/material";
import { SOURCE_LABELS } from "./format";

/**
 * A proxy log row's agent type, version, where the type came from, and
 * session, under its timestamp. Nothing for a row without them.
 */
const AgentCaption = ({ attributes }) => {
  const { agent_type_id: type, agent_type_version: version, agent_type_source: source, session_id: session } =
    attributes?.identity || {};
  if (!type && !session) return null;
  return (
    <Box sx={{ mt: 0.5, wordBreak: "break-all" }} data-testid="agent-caption">
      {type && (
        <Typography variant="caption" color="text.secondary" component="div">
          Agent type: {[type, version].filter(Boolean).join(" ")}
          {source && ` (${(SOURCE_LABELS[source] || source).toLowerCase()})`}
        </Typography>
      )}
      {session && (
        <Typography variant="caption" color="text.secondary" component="div">
          Session: {session}
        </Typography>
      )}
    </Box>
  );
};

export default AgentCaption;
