import React from "react";
import { Box, Typography } from "@mui/material";
import { VisibleRun } from "../apps/promptTemplates/VisibleText";

// Who an App's token client is, for whoever approves it (TAS-154). The
// client and tenant come from a token its platform signed, so they may hold
// anything: characters that cannot be seen, change the text's direction or
// look like others are marked with their code point, and spaces are kept, so
// that two clients that differ never read the same.

/** The client registered with a Workload Authorization Grant. */
export const isWAGClient = (client) => client?.origin === "wag";

const valueSx = {
  fontFamily: "monospace",
  whiteSpace: "pre-wrap",
  overflowWrap: "anywhere",
  direction: "ltr",
  unicodeBidi: "isolate-override",
};

/** VisibleValue is a value of a token, whole and exactly as stored. */
export const VisibleValue = ({ value, ...props }) => (
  <Box component="span" sx={valueSx} {...props}>
    <VisibleRun text={value || ""} />
  </Box>
);

const Line = ({ label, children }) => (
  <Typography component="span" variant="body2" sx={{ display: "block" }}>
    {label}: {children}
  </Typography>
);

/**
 * The client, issuer and tenant of a token client binding: client is the
 * binding (GET /apps/:id/token-binding) or its summary in the Apps list.
 */
const TokenClientIdentity = ({ client }) => {
  const { issuer } = client;
  return (
    <Box component="span" data-testid="token-client-identity" sx={{ display: "block", my: 0.5 }}>
      <Line label={isWAGClient(client) ? "Agent (sub)" : "Client ID"}>
        <VisibleValue value={client.client_id} data-testid="identity-client" />
      </Line>
      <Line label="Issuer">{issuer ? `${issuer.name} (${issuer.slug})` : "deleted"}</Line>
      <Line label="Tenant">
        {client.tenant_id ? <VisibleValue value={client.tenant_id} data-testid="identity-tenant" /> : "none"}
      </Line>
    </Box>
  );
};

export default TokenClientIdentity;
