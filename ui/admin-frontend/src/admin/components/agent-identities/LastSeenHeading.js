import React from "react";
import { Box, Tooltip } from "@mui/material";
import InfoOutlinedIcon from "@mui/icons-material/InfoOutlined";
import { LAST_SEEN_DAYS } from "../../services/agentIdentityService";

// Which calls the API counts (analytics.GetAppsLastSeen).
export const LAST_SEEN_HELP = `The latest model call, or MCP call through a Tyk Gateway, in the last ${LAST_SEEN_DAYS} days. Calls to AI Studio's tools and data sources don't count.`;

/** "Last seen" as a column heading or field label, with the calls it counts. */
const LastSeenHeading = () => (
  <Box component="span" sx={{ display: "inline-flex", alignItems: "center", gap: 0.5 }}>
    Last seen
    <Tooltip title={LAST_SEEN_HELP}>
      <InfoOutlinedIcon fontSize="inherit" tabIndex={0} role="img" aria-label="About last seen" aria-hidden={false} />
    </Tooltip>
  </Box>
);

export default LastSeenHeading;
