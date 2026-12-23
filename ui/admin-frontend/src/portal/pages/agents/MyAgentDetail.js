import React, { useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Container,
  Grid,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  Typography,
} from "@mui/material";
import MyAgentAccess, { NotStopped, SuspendAtProviderNotice } from "./MyAgentAccess";
import { MyAgentStatusChip } from "./MyAgents";
import {
  BINDING_KIND_LABELS,
  errorText,
  getMyAgent,
  lastSeenText,
  ownerText,
  spendText,
} from "../../services/myAgentsService";

// One of my agents (znqr.69): owner, project, type, assurance, status, spend
// this period against its allocation, last seen, and the identities bound to
// it (identifiers only; the API never sends a secret).

const Field = ({ label, children, testId }) => (
  <Grid item xs={12} sm={6} md={4}>
    <Typography variant="caption" color="text.secondary">
      {label}
    </Typography>
    <Typography variant="body1" component="div" data-testid={testId}>
      {children}
    </Typography>
  </Grid>
);

const MyAgentDetail = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const [body, setBody] = useState(null);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState(null);

  useEffect(() => {
    let live = true;
    setBody(null);
    setNotFound(false);
    setError(null);
    getMyAgent(id)
      .then((r) => live && setBody(r))
      .catch((e) => {
        if (!live) return;
        if (e?.response?.status === 404) setNotFound(true);
        else setError(errorText(e, "Could not load the agent"));
      });
    return () => {
      live = false;
    };
  }, [id]);

  const back = (
    <Button size="small" onClick={() => navigate("/portal/agents")} sx={{ mb: 1 }}>
      Back to agents
    </Button>
  );

  if (notFound || error) {
    return (
      <Container maxWidth="lg" sx={{ py: 3 }}>
        {back}
        {notFound ? (
          <Typography data-testid="my-agent-not-found">This agent does not exist or is not one of yours.</Typography>
        ) : (
          <Alert severity="error">{error}</Alert>
        )}
      </Container>
    );
  }
  if (!body) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 6 }}>
        <CircularProgress />
      </Box>
    );
  }
  const agent = body.data;
  const bindings = agent.bindings || [];

  return (
    <Container maxWidth="lg" sx={{ py: 3 }}>
      {back}
      <Box sx={{ display: "flex", alignItems: "center", gap: 2, mb: 1 }}>
        <Typography variant="h4">{agent.name}</Typography>
        <MyAgentStatusChip status={agent.agent_status} />
        {!agent.can_manage && <Chip size="small" label="Read-only" />}
      </Box>
      {agent.description && (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          {agent.description}
        </Typography>
      )}
      {!agent.key_active && agent.agent_status === "active" && (
        <>
          <Alert severity="info" sx={{ mb: 2 }}>
            This agent's key is switched off, so AI Studio's gateways refuse its calls.
          </Alert>
          <NotStopped agent={agent} action="key_off" />
        </>
      )}
      <SuspendAtProviderNotice agent={agent} />
      <Grid container spacing={2} sx={{ mb: 3 }}>
        <Field label="Owner" testId="my-agent-owner">
          {ownerText(agent)}
        </Field>
        {/* Another user's agent leaves out a project the caller is not in,
            so no project there is not "None". */}
        {(agent.mine || agent.project_id) && (
          <Field label="Project" testId="my-agent-project">
            {agent.project_id ? agent.project_name || `Project ${agent.project_id}` : "None"}
          </Field>
        )}
        <Field label="Agent type">{agent.agent_type || "None"}</Field>
        <Field label="Minimum assurance">{agent.min_assurance || "None"}</Field>
        <Field label="Spend this period" testId="my-agent-spend">
          {spendText(agent.usage, body.spend_tracked)}
        </Field>
        <Field label="Last seen" testId="my-agent-last-seen">
          {lastSeenText(agent)}
        </Field>
      </Grid>

      <MyAgentAccess agent={agent} />

      <Typography variant="h6" gutterBottom>
        Identities
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Each of these identifies a call as this agent.
      </Typography>
      {bindings.length === 0 ? (
        <Typography variant="body2" data-testid="my-agent-no-bindings">
          No identity is bound to this agent.
        </Typography>
      ) : (
        <Table size="small">
          <TableHead>
            <TableRow>
              <TableCell>Kind</TableCell>
              <TableCell>Identifier</TableCell>
              <TableCell>Tenant</TableCell>
              <TableCell>Approval</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {bindings.map((b) => (
              <TableRow key={b.id} data-testid={`my-agent-binding-${b.id}`}>
                <TableCell>{BINDING_KIND_LABELS[b.kind] || b.kind}</TableCell>
                <TableCell sx={{ wordBreak: "break-all" }}>{b.value}</TableCell>
                <TableCell>{b.tenant_id || "—"}</TableCell>
                <TableCell>{b.approval_status || "—"}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </Container>
  );
};

export default MyAgentDetail;
