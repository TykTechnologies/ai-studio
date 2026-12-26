import React from "react";
import { Box, Link } from "@mui/material";
import { GOVERNANCE_IDP, GOVERNANCE_LABELS, governanceLabel, governedOutsideStudio } from "../mcp/MCPGovernanceChip";

// The part of the Suspend and Revoke confirmations about MCP servers whose
// access AI Studio does not govern (znqr.46), also shown in the portal for an
// agent that is suspended, revoked or has its key or its App off (znqr.71). It states what the action does
// not reach and claims no enforcement for those servers.

const IDP_GUIDANCE =
  "Where access is managed by your identity provider, revoke the agent there. Tokens already issued or exchanged stay valid at the gateway until they expire.";
// External and unknown modes: there may be nothing to revoke (a keyless
// server), so it points at the server's settings and names no credential.
const OTHER_GUIDANCE = "Where it is managed outside AI Studio, or AI Studio cannot tell, only the server's own authentication settings can limit access.";
const RECORD_STAYS = "The agent record stays in AI Studio for inventory and attribution.";

const isWebURL = (s) => /^https?:\/\//i.test(s || "");

/** Issuers, those that are web addresses as links. */
export const Issuers = ({ issuers }) =>
  issuers.map((iss, i) => (
    <React.Fragment key={iss}>
      {i > 0 && ", "}
      {isWebURL(iss) ? (
        <Link href={iss} target="_blank" rel="noopener noreferrer">
          {iss}
        </Link>
      ) : (
        iss
      )}
    </React.Fragment>
  ));

const ACTION_VERB = { suspend: "Suspending", revoke: "Revoking", key_off: "Switching the key off", app_off: "Switching the App off", awaiting_approval: "Waiting for approval" };

/**
 * AgentMCPGovernanceNotice lists the agent App's MCP servers that are
 * governed by an identity provider or outside AI Studio. servers is the
 * App's mcp_servers, which the App response omits when there are none;
 * action is "suspend", "revoke", "key_off", "app_off" or "awaiting_approval". Renders nothing when every server is
 * governed by AI Studio. Inline elements only: it is rendered inside the
 * dialog's text.
 */
const AgentMCPGovernanceNotice = ({ servers, action }) => {
  const outside = (servers || []).filter((s) => governedOutsideStudio(s.governance));
  if (outside.length === 0 || !ACTION_VERB[action]) return null;
  const isIdP = (s) => s.governance?.mode === GOVERNANCE_IDP;
  const known = outside.every((s) => GOVERNANCE_LABELS[s.governance?.mode]);
  return (
    <Box component="span" sx={{ display: "block", mt: 1 }} data-testid="agent-mcp-governance-notice">
      <Box component="span" sx={{ display: "block" }}>
        {ACTION_VERB[action]} {known ? "does" : "may"} not stop every way this agent can reach these MCP servers. AI Studio controls only the
        keys it issues:
      </Box>
      {outside.map((s) => (
        <Box component="span" key={s.id} sx={{ display: "block", pl: 2 }} data-testid={`agent-mcp-governance-${s.id}`}>
          {s.name}: {governanceLabel(s.governance)}
          {isIdP(s) && s.governance.issuers?.length > 0 && (
            <>
              {" "}
              (<Issuers issuers={s.governance.issuers} />)
            </>
          )}
          .
        </Box>
      ))}
      <Box component="span" sx={{ display: "block", mt: 1 }}>
        {outside.some(isIdP) && `${IDP_GUIDANCE} `}
        {!outside.every(isIdP) && `${OTHER_GUIDANCE} `}
        {(action === "suspend" || action === "revoke") && RECORD_STAYS}
      </Box>
    </Box>
  );
};

export default AgentMCPGovernanceNotice;
