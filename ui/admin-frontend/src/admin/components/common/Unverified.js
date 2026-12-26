import React from "react";
import { Typography } from "@mui/material";

// How an actor or subject was established. A name that was only declared or
// asserted is the caller's word, so it is marked wherever it is shown. Older
// records do not say.
const VERIFICATION_LABELS = {
  verified: "Verified",
  asserted: "Asserted by the agent",
  declared: "Declared, not verified",
  none: "None",
};

export const verificationLabel = (v) => VERIFICATION_LABELS[v] || v || "Not recorded";

/** The mark after a name that was not verified; nothing for any other. */
const Unverified = ({ verification }) =>
  verification === "asserted" || verification === "declared" ? (
    <Typography component="span" variant="caption" color="warning.main">
      ({verificationLabel(verification).toLowerCase()})
    </Typography>
  ) : null;

export default Unverified;
