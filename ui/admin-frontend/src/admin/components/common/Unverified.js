import React from "react";
import { Typography } from "@mui/material";

// How an actor or subject was established. Older records do not say.
const VERIFICATION_LABELS = {
  verified: "Verified",
  asserted: "Asserted by the agent",
  declared: "Declared, not verified",
  none: "None",
};

export const verificationLabel = (v) => VERIFICATION_LABELS[v] || v || "Not recorded";

// What is said next to a name; any other value than these is not verified.
const MARKS = {
  asserted: "asserted by the agent",
  declared: "declared, not verified",
};

/**
 * The mark after a name that was not verified: every value but "verified",
 * whatever it is, is marked. Only a record that does not say is not.
 */
const Unverified = ({ verification }) =>
  !verification || verification === "verified" ? null : (
    <Typography component="span" variant="caption" color="warning.main">
      ({MARKS[verification] || "not verified"})
    </Typography>
  );

export default Unverified;
