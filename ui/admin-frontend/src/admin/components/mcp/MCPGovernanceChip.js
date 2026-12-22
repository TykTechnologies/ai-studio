import React from "react";
import { Chip, Tooltip } from "@mui/material";

// Who governs access to an MCP server: the `governance.mode` the API
// derives from the proxy's consumer authentication (models.MCPGovernanceMode).
export const GOVERNANCE_STUDIO = "studio";
export const GOVERNANCE_IDP = "idp";
export const GOVERNANCE_EXTERNAL = "external";

export const GOVERNANCE_LABELS = {
  [GOVERNANCE_STUDIO]: "Access managed by AI Studio",
  [GOVERNANCE_IDP]: "Access managed by your identity provider",
  [GOVERNANCE_EXTERNAL]: "Access managed outside AI Studio",
};

const UNKNOWN_LABEL = "AI Studio cannot tell how access to this server is managed";

/** What the mode says, for a missing or unknown one too. */
export const governanceLabel = (governance) => GOVERNANCE_LABELS[governance?.mode] || UNKNOWN_LABEL;

const issuerText = (issuers) => (issuers?.length ? ` Issuer: ${issuers.join(", ")}.` : "");

export const governanceHelp = (governance) => {
  switch (governance?.mode) {
    case GOVERNANCE_STUDIO:
      return "The gateway accepts keys AI Studio issues for Apps.";
    case GOVERNANCE_IDP:
      return `The gateway accepts tokens from an identity provider. Those tokens are granted and revoked there, not in AI Studio. If the server also accepts keys AI Studio issues, those are revoked in AI Studio.${issuerText(governance.issuers)}`;
    case GOVERNANCE_EXTERNAL:
      return "At least one way in is controlled neither by AI Studio nor by your identity provider (for example no authentication, mTLS, HMAC, a custom plugin, or a key AI Studio does not issue).";
    default:
      return `${UNKNOWN_LABEL}.`;
  }
};

/**
 * True unless AI Studio governs access to the server. It fails toward a
 * warning: a missing or unknown mode (an older server, a future mode) is
 * not studio.
 */
export const governedOutsideStudio = (governance) => governance?.mode !== GOVERNANCE_STUDIO;

/**
 * MCPGovernanceChip shows who governs access to an MCP server. External
 * servers get a neutral chip: keyless in particular must not read as governed.
 */
const MCPGovernanceChip = ({ governance, size = "small" }) => {
  const mode = governance?.mode;
  if (!GOVERNANCE_LABELS[mode]) return null;
  const color = mode === GOVERNANCE_STUDIO ? "primary" : mode === GOVERNANCE_IDP ? "info" : "default";
  return (
    <Tooltip title={governanceHelp(governance)}>
      <Chip size={size} variant="outlined" color={color} label={GOVERNANCE_LABELS[mode]} data-testid={`governance-${mode}`} />
    </Tooltip>
  );
};

export default MCPGovernanceChip;
