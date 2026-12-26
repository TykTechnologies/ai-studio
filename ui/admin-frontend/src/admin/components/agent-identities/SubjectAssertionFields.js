import React from "react";
import { FormControlLabel, FormHelperText, Switch, TextField, Box } from "@mui/material";

const ANY_VALUE = "Empty: the agent may name anyone.";

/** What an agent may put in X-Tyk-User-Id, in words. */
export const subjectAssertionText = ({ may_assert_subject: may, assert_subject_pattern: pattern }) => {
  if (!may) return "Not allowed";
  return pattern || "Anyone";
};

/**
 * Whether an agent may name the user it acts for, and which users. Only a
 * full administrator can change it, so mount it for one only.
 */
const SubjectAssertionFields = ({ mayAssert, pattern, onChange, error = "", disabled = false }) => (
  <Box sx={{ mt: 1 }}>
    <FormControlLabel
      control={
        <Switch
          checked={mayAssert}
          onChange={(e) => onChange({ may_assert_subject: e.target.checked })}
          disabled={disabled}
          inputProps={{ "data-testid": "agent-may-assert" }}
        />
      }
      label="May name the user it acts for"
    />
    <FormHelperText sx={{ mb: 2 }}>
      The agent names the user in the X-Tyk-User-Id header. Microgateways record the name as asserted, not verified. It
      gives the agent none of that user's access.
    </FormHelperText>
    <TextField
      fullWidth
      label="Users it may name"
      error={Boolean(error)}
      helperText={error || `Exact values or *@domain, separated by commas. ${ANY_VALUE}`}
      value={pattern}
      onChange={(e) => onChange({ assert_subject_pattern: e.target.value })}
      disabled={disabled || !mayAssert}
      inputProps={{ "data-testid": "agent-assert-pattern" }}
    />
  </Box>
);

export default SubjectAssertionFields;
