import React from "react";
import { Typography } from "@mui/material";

/** Those that say what no policy can lock: where prompts and credentials go. */
export const exposures = (warnings) => (warnings || []).filter((w) => w.code === "exposes");

/** What an agent does differently from the policy, in AI Studio's words. */
const WarningList = ({ warnings }) => (
  <ul>
    {(warnings || []).map((w) => (
      <li key={`${w.field}-${w.message}`}>
        <Typography variant="body2">
          {w.field && <code>{w.field}</code>} {w.message}
        </Typography>
      </li>
    ))}
  </ul>
);

export default WarningList;
