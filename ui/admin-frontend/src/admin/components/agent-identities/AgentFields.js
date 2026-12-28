import React from "react";
import { MenuItem, TextField } from "@mui/material";
import { ASSURANCE_LEVELS } from "../../services/agentIdentityService";

// The identity assurance a call as the agent must carry (models.ValidateMinAssurance).
const ASSURANCE_LABELS = { key: "Key", jwt: "JWT", delegated: "Delegated", attested: "Attested" };
export const ASSURANCE_OPTIONS = [
  { value: "", label: "None" },
  ...ASSURANCE_LEVELS.map((value) => ({ value, label: ASSURANCE_LABELS[value] || value })),
];

/**
 * An agent App's own fields: its type and its minimum assurance. Setting a
 * minimum assurance is Enterprise, so the Community Edition leaves it out. A
 * value stored there (`storedAssurance`, from an earlier Enterprise license)
 * is shown and can be cleared: the API refuses only a new one, and the
 * gateways refuse the agent's calls while it is set.
 */
const AgentFields = ({
  agentType,
  minAssurance,
  storedAssurance = "",
  onChange,
  isEnterprise,
  disabled = false,
  testIdPrefix = "agent",
  sx = { mb: 2 },
}) => {
  const options = isEnterprise
    ? ASSURANCE_OPTIONS
    : ASSURANCE_OPTIONS.filter((o) => o.value === "" || o.value === storedAssurance);
  const assuranceHelp = isEnterprise
    ? "The least identity assurance a call as the agent must carry."
    : "Minimum assurance is an Enterprise feature. You can only clear it.";
  return (
    <>
      <TextField
        fullWidth
        label="Agent type"
        helperText='A label for the kind of agent, such as "coding" or "support".'
        value={agentType || ""}
        onChange={(e) => onChange({ agent_type: e.target.value })}
        disabled={disabled}
        inputProps={{ "data-testid": `${testIdPrefix}-type` }}
        sx={sx}
      />
      {(isEnterprise || storedAssurance) && (
        <TextField
          select
          fullWidth
          label="Minimum assurance"
          helperText={assuranceHelp}
          value={minAssurance || ""}
          onChange={(e) => onChange({ min_assurance: e.target.value })}
          disabled={disabled}
          SelectProps={{ SelectDisplayProps: { "data-testid": `${testIdPrefix}-assurance` } }}
          sx={sx}
        >
          {options.map((o) => (
            <MenuItem key={o.value || "none"} value={o.value}>
              {o.label}
            </MenuItem>
          ))}
        </TextField>
      )}
    </>
  );
};

export default AgentFields;
