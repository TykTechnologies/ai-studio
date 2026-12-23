import React from "react";
import { Tooltip, Typography } from "@mui/material";
import { UNKNOWN_USER, UNKNOWN_USER_HINT } from "./format";

// The person of a coding session, never the App owner in their place.
const SessionUserCell = ({ session }) =>
  session.user_id ? (
    session.user_name || `User ${session.user_id}`
  ) : (
    <Tooltip title={UNKNOWN_USER_HINT}>
      <Typography component="span" variant="body2" color="text.secondary">
        {UNKNOWN_USER}
      </Typography>
    </Tooltip>
  );

export default SessionUserCell;
