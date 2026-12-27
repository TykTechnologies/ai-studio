import React from "react";
import { Alert, Box, Chip, Table, TableBody, TableCell, TableHead, TableRow, Typography } from "@mui/material";
import MCPGovernanceChip, { GOVERNANCE_IDP, GOVERNANCE_LABELS, governanceLabel, governedOutsideStudio } from "../../../admin/components/mcp/MCPGovernanceChip";
import AgentMCPGovernanceNotice, { Issuers } from "../../../admin/components/agent-identities/AgentMCPGovernanceNotice";

// What one of my agents can reach (znqr.71): `access` of the agent's
// detail, the resources the gateways serve to it (services.AgentAccessOf).

const ROUTE_KIND_LABELS = { llm: "Model provider", model_router: "Model Router", semantic_router: "Semantic Router" };

const modelsText = (route) => {
  const names = route.any_model ? "Any model" : route.models.join(", ") || "—";
  return route.default_model ? `${names} (default ${route.default_model})` : names;
};

const toolAccessText = (tool) =>
  [tool.rest_access_enabled && "REST", tool.mcp_access_enabled && "MCP"].filter(Boolean).join(", ");

const Section = ({ title, columns, rows, empty, testId }) => (
  <Box sx={{ mb: 2 }} data-testid={testId}>
    <Typography variant="subtitle1">{title}</Typography>
    {rows.length === 0 ? (
      <Typography variant="body2" color="text.secondary">
        {empty}
      </Typography>
    ) : (
      <Table size="small">
        <TableHead>
          <TableRow>
            {columns.map((c) => (
              <TableCell key={c}>{c}</TableCell>
            ))}
          </TableRow>
        </TableHead>
        <TableBody>{rows}</TableBody>
      </Table>
    )}
  </Box>
);

const issuersOf = (servers) => [...new Set(servers.flatMap((s) => s.governance?.issuers || []))];

/**
 * What is switched off on an active agent: its App (app_off) or its own key
 * (key_off). Either stops all its calls, by its other identities too. Null
 * when both are on, or when it has no key and its App is on.
 */
export const switchedOff = (agent) => {
  if (agent.agent_status !== "active") return null;
  if (!agent.app_active) return "app_off";
  return (agent.bindings || []).some((b) => b.switched_off) ? "key_off" : null;
};

/**
 * Where to suspend an agent that AI Studio cannot stop: everything it
 * reaches is governed by an identity provider (suspend_in idp). Shown to
 * whoever could suspend it otherwise. For an agent that is not active or has
 * its key or its App off, NotStopped says so to everybody.
 */
export const SuspendAtProviderNotice = ({ agent }) => {
  if (agent.suspend_in !== "idp" || !agent.can_manage || agent.agent_status !== "active" || switchedOff(agent)) return null;
  const issuers = issuersOf(agent.access?.mcp_servers || []);
  return (
    <Alert severity="info" sx={{ mb: 2 }} data-testid="my-agent-suspend-at-provider">
      To suspend this agent, suspend it at your identity provider
      {issuers.length > 0 && (
        <>
          {" "}
          (<Issuers issuers={issuers} />)
        </>
      )}
      , which governs access to everything it can reach. Tokens already issued or exchanged stay valid at the gateway until they expire.
    </Alert>
  );
};

/** The MCP servers that an agent may still reach though it is suspended or revoked, awaits approval, or has its key or its App off. */
export const NotStopped = ({ agent, action }) => {
  const servers = agent.access?.mcp_servers || [];
  if (!servers.some((s) => governedOutsideStudio(s.governance))) return null;
  return (
    <Alert severity="warning" sx={{ mb: 2 }} data-testid="my-agent-not-stopped">
      <AgentMCPGovernanceNotice servers={servers} action={action} />
    </Alert>
  );
};

// The gateways named here are AI Studio's own: a Tyk Gateway decides for
// itself about an MCP server that AI Studio does not govern (NotStopped).
const introText = (agent, hasBudget) => {
  if (agent.awaiting_approval) return "This is what it can reach once it is approved.";
  switch (agent.agent_status) {
    case "active":
      return `A call can still be refused, for example ${hasBudget ? "over the agent's budget or " : ""}for how it signed in.`;
    case "revoked":
      return "The agent is revoked for good, so AI Studio's gateways refuse its calls. This is what it was given.";
    default:
      return `The agent is ${agent.agent_status}, so AI Studio's gateways refuse its calls. This is what it can reach when it is active.`;
  }
};

const MyAgentAccess = ({ agent, hasBudget }) => {
  const { access, agent_status: status } = agent;
  return (
    <Box sx={{ mb: 3 }}>
      <Typography variant="h6" gutterBottom>
        What it can reach
      </Typography>
      {!access ? (
        <Alert severity="warning" data-testid="my-agent-access-unknown">
          What this agent can reach could not be read. Try again later.
        </Alert>
      ) : (
        <>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }} data-testid="my-agent-access-intro">
            {introText(agent, hasBudget)}
          </Typography>
          {status !== "active" && !agent.awaiting_approval && <NotStopped agent={agent} action={status === "revoked" ? "revoke" : "suspend"} />}
          <Section
            title="Models"
            testId="my-agent-models"
            columns={["Name", "Kind", "Models"]}
            empty="No models."
            rows={access.models.map((m) => (
              <TableRow key={`${m.kind}-${m.id}`}>
                <TableCell>{m.name}</TableCell>
                <TableCell>{ROUTE_KIND_LABELS[m.kind] || m.kind}</TableCell>
                <TableCell sx={{ wordBreak: "break-word" }}>{modelsText(m)}</TableCell>
              </TableRow>
            ))}
          />
          <Section
            title="Tools"
            testId="my-agent-tools"
            columns={["Name", "Access", "Operations"]}
            empty="No tools."
            rows={access.tools.map((tool) => (
              <TableRow key={tool.id}>
                <TableCell>{tool.name}</TableCell>
                <TableCell>{toolAccessText(tool)}</TableCell>
                <TableCell sx={{ wordBreak: "break-word" }}>{tool.operations.join(", ") || "None"}</TableCell>
              </TableRow>
            ))}
          />
          <Section
            title="MCP servers"
            testId="my-agent-mcp-servers"
            columns={["Name", "Access managed by", "Identity provider"]}
            empty="No MCP servers."
            rows={access.mcp_servers.map((s) => (
              <TableRow key={s.id}>
                <TableCell>{s.name}</TableCell>
                <TableCell>
                  <MCPGovernanceChip governance={s.governance} />
                  {!GOVERNANCE_LABELS[s.governance?.mode] && governanceLabel(s.governance)}
                </TableCell>
                <TableCell sx={{ wordBreak: "break-all" }}>
                  {s.governance?.mode === GOVERNANCE_IDP && s.governance.issuers?.length ? <Issuers issuers={s.governance.issuers} /> : "—"}
                </TableCell>
              </TableRow>
            ))}
          />
          {access.datasources.length > 0 && (
            <Box data-testid="my-agent-datasources">
              <Typography variant="subtitle1">Datasources</Typography>
              <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap" }}>
                {access.datasources.map((d) => (
                  <Chip key={d.id} size="small" label={d.name} />
                ))}
              </Box>
            </Box>
          )}
        </>
      )}
    </Box>
  );
};

export default MyAgentAccess;
