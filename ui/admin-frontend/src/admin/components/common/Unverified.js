import React from "react";
import { Typography } from "@mui/material";

// How an actor or subject was established. Older records do not say.
const VERIFICATION_LABELS = new Map([
  ["verified", "Verified"],
  ["asserted", "Asserted by the agent"],
  ["declared", "Declared, not verified"],
  ["none", "None"],
]);

export const verificationLabel = (v) => VERIFICATION_LABELS.get(v) || v || "Not recorded";

// What is said next to a name; any other value than these is not verified.
const MARKS = new Map([
  ["asserted", "asserted by the agent"],
  ["declared", "declared, not verified"],
]);

/**
 * The mark after a name that was not verified: every value but "verified",
 * whatever it is, is marked. Only a record that does not say is not, unless
 * sayMissing: for a name that stands for many calls, it then says that how
 * the name was established is not known.
 */
const Unverified = ({ verification, sayMissing = false }) => {
  if (verification === "verified" || (!verification && !sayMissing)) return null;
  return (
    <Typography component="span" variant="caption" color={verification ? "warning.main" : "text.secondary"}>
      ({verification ? MARKS.get(verification) || "not verified" : "verification not recorded"})
    </Typography>
  );
};

export default Unverified;
