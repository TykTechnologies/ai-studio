import React from "react";
import { Box, Link } from "@mui/material";
import { GOVERNANCE_EXTERNAL, GOVERNANCE_IDP, governedOutsideStudio } from "../mcp/MCPGovernanceChip";

// The part of the Suspend and Revoke confirmations about MCP servers whose
// access AI Studio does not govern (znqr.46). It states what the action does
// not reach and claims no enforcement for those servers.

const TOKENS_STAY_VALID = "Tokens already issued or exchanged stay valid at the gateway until they expire.";
const RECORD_STAYS = "The agent record stays in AI Studio for inventory and attribution.";

const isWebURL = (s) => /^https?:\/\//i.test(s || "");

const Issuers = ({ issuers }) =>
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

/**
 * AgentMCPGovernanceNotice lists the agent App's MCP servers that are
 * governed by an identity provider or outside AI Studio. servers is the
 * App's mcp_servers, which the App response omits when there are none;
 * action is "suspend" or "revoke". Renders nothing when every server is
 * governed by AI Studio. Inline elements only: it is rendered inside the
 * dialog's text.
 */
const ACTION_VERB = { suspend: "Suspending", revoke: "Revoking" };

const AgentMCPGovernanceNotice = ({ servers, action }) => {
  const outside = (servers || []).filter((s) => governedOutsideStudio(s.governance));
  if (outside.length === 0 || !ACTION_VERB[action]) return null;
  return (
    <Box component="span" sx={{ display: "block", mt: 1 }} data-testid="agent-mcp-governance-notice">
      <Box component="span" sx={{ display: "block" }}>
        {outside.every((s) => [GOVERNANCE_IDP, GOVERNANCE_EXTERNAL].includes(s.governance?.mode))
          ? `${ACTION_VERB[action]} does not stop this agent's access to these MCP servers. AI Studio does not issue or revoke their credentials:`
          : `${ACTION_VERB[action]} may not stop this agent's access to these MCP servers. AI Studio does not issue or revoke the credentials of those it names as managed elsewhere:`}
      </Box>
      {outside.map((s) => (
        <Box component="span" key={s.id} sx={{ display: "block", pl: 2 }} data-testid={`agent-mcp-governance-${s.id}`}>
          {s.name}:{" "}
          {s.governance?.mode === GOVERNANCE_IDP ? (
            <>
              access is managed by your identity provider
              {s.governance?.issuers?.length > 0 && (
                <>
                  {" "}
                  (<Issuers issuers={s.governance.issuers} />)
                </>
              )}
            </>
          ) : s.governance?.mode === GOVERNANCE_EXTERNAL ? (
            "access is managed outside AI Studio"
          ) : (
            "AI Studio cannot tell how access to this server is managed"
          )}
          .
        </Box>
      ))}
      <Box component="span" sx={{ display: "block", mt: 1 }}>
        {TOKENS_STAY_VALID} To stop access there, revoke it where it is managed. {RECORD_STAYS}
      </Box>
    </Box>
  );
};

export default AgentMCPGovernanceNotice;
