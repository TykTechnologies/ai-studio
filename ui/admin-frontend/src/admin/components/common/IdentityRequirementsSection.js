import React from "react";
import { AccordionDetails, AccordionSummary, Grid, MenuItem, TextField, Typography } from "@mui/material";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import { StyledAccordion } from "../../styles/sharedStyles";
import { useEdition } from "../../context/EditionContext";

// Identity requirements of an LLM or a datasource (identity contract section
// 5): what the identity behind a gateway request must meet to reach the
// resource. Enforcing them is Enterprise, so the section is hidden in the
// Community Edition and the form then sends no identity_requirements (the
// stored value is kept).

export const ASSURANCE_LEVELS = [
  { value: "key", label: "Key: an API key or App secret" },
  { value: "jwt", label: "JWT: a token from a trusted issuer" },
  { value: "delegated", label: "Delegated: a token acting for a subject" },
  { value: "attested", label: "Attested: a workload identity (SPIFFE, mTLS)" },
];

export const SUBJECT_REQUIREMENTS = [
  { value: "verified", label: "A verified subject" },
  { value: "verified_or_asserted", label: "A verified subject, or one an Agent may assert" },
];

export const emptyIdentityRequirements = () => ({
  min_assurance: "",
  require_subject: "",
  max_delegation_depth: "",
  required_acr: "",
});

/** The form state of the requirements in an API response. */
export const identityRequirementsFromResponse = (r) => ({
  min_assurance: r?.min_assurance || "",
  require_subject: r?.require_subject && r.require_subject !== "none" ? r.require_subject : "",
  max_delegation_depth: r?.max_delegation_depth ? String(r.max_delegation_depth) : "",
  required_acr: r?.required_acr || "",
});

/** The request body's identity_requirements object (every field, so a save replaces the stored one). */
export const identityRequirementsToRequest = (form) => {
  const f = form || emptyIdentityRequirements();
  const depth = String(f.max_delegation_depth ?? "").trim();
  return {
    min_assurance: f.min_assurance || "",
    require_subject: f.require_subject || "",
    max_delegation_depth: depth === "" ? 0 : Number(depth),
    required_acr: (f.required_acr || "").trim().split(/\s+/).filter(Boolean).join(" "),
  };
};

/** Field errors, keyed by field (empty when valid). Mirrors authidentity.Requirements.Validate. */
export const validateIdentityRequirements = (form) => {
  const errors = {};
  const depth = String(form?.max_delegation_depth ?? "").trim();
  if (depth !== "" && !/^\d+$/.test(depth)) {
    errors.max_delegation_depth = "A whole number, 0 or more (empty or 0 is no cap)";
  }
  if (/["\\]/.test(form?.required_acr || "")) {
    errors.required_acr = "ACR values cannot contain quotes or backslashes";
  }
  return errors;
};

/**
 * The "Identity requirements" section of the LLM and datasource forms.
 * value is the form state from identityRequirementsFromResponse.
 */
export const IdentityRequirementsSection = ({ value, onChange, resourceLabel, errors = {} }) => {
  const { isEnterprise } = useEdition();
  if (!isEnterprise) return null;
  const v = value || emptyIdentityRequirements();
  const set = (name, x) => onChange({ ...v, [name]: x });
  return (
    <StyledAccordion data-testid="identity-requirements-section">
      <AccordionSummary expandIcon={<ExpandMoreIcon />}>
        <Typography>Identity requirements</Typography>
      </AccordionSummary>
      <AccordionDetails>
        <Typography variant="body2" color="text.secondary" paragraph>
          What the identity behind a request must meet to reach this {resourceLabel}. The gateway refuses a request that
          falls short; leave a field empty to require nothing.
        </Typography>
        <Grid container spacing={3}>
          <Grid item xs={12} md={6}>
            <TextField
              select
              fullWidth
              label="Minimum assurance"
              name="min_assurance"
              value={v.min_assurance}
              onChange={(e) => set("min_assurance", e.target.value)}
              SelectProps={{ displayEmpty: true }}
              InputLabelProps={{ shrink: true }}
              helperText="The weakest way of proving the caller's identity that is accepted."
            >
              <MenuItem value="">Any</MenuItem>
              {ASSURANCE_LEVELS.map((a) => (
                <MenuItem key={a.value} value={a.value}>
                  {a.label}
                </MenuItem>
              ))}
            </TextField>
          </Grid>
          <Grid item xs={12} md={6}>
            <TextField
              select
              fullWidth
              label="Subject"
              name="require_subject"
              value={v.require_subject}
              onChange={(e) => set("require_subject", e.target.value)}
              SelectProps={{ displayEmpty: true }}
              InputLabelProps={{ shrink: true }}
              helperText="Whether a request must name the person it is for."
            >
              <MenuItem value="">Not required</MenuItem>
              {SUBJECT_REQUIREMENTS.map((s) => (
                <MenuItem key={s.value} value={s.value}>
                  {s.label}
                </MenuItem>
              ))}
            </TextField>
          </Grid>
          <Grid item xs={12} md={6}>
            <TextField
              fullWidth
              type="number"
              label="Maximum delegation depth"
              name="max_delegation_depth"
              value={v.max_delegation_depth}
              onChange={(e) => set("max_delegation_depth", e.target.value)}
              placeholder="No cap"
              InputLabelProps={{ shrink: true }}
              inputProps={{ min: 0, step: 1 }}
              error={Boolean(errors.max_delegation_depth)}
              helperText={errors.max_delegation_depth || "How many agents may stand between the subject and the request."}
            />
          </Grid>
          <Grid item xs={12} md={6}>
            <TextField
              fullWidth
              label="Required authentication context (acr)"
              name="required_acr"
              value={v.required_acr}
              onChange={(e) => set("required_acr", e.target.value)}
              placeholder="None"
              InputLabelProps={{ shrink: true }}
              error={Boolean(errors.required_acr)}
              helperText={
                errors.required_acr ||
                "Space-separated acr values, any one accepted. A subject without one is asked to sign in again with it."
              }
            />
          </Grid>
        </Grid>
      </AccordionDetails>
    </StyledAccordion>
  );
};
