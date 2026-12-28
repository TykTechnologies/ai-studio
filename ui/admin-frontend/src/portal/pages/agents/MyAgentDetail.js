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
import { AssuranceHeading, assuranceLevelsText } from "../../../admin/components/agent-identities/AssuranceLevels";
import LastSeenHeading from "../../../admin/components/agent-identities/LastSeenHeading";
import { useIsEnterprise } from "../../../admin/context/EditionContext";
import MyAgentAccess, { NotStopped, SuspendAtProviderNotice, switchedOff } from "./MyAgentAccess";
import { AdminSuspendedChip, AwaitingApprovalChip, MyAgentStatusChip } from "./MyAgents";
import {
  BINDING_KIND_LABELS,
  errorText,
  getMyAgent,
  lastSeenText,
  ownerText,
  resumeMyAgent,
  spendText,
  suspendMyAgent,
} from "../../services/myAgentsService";

// One of my agents (znqr.69): owner, project, type, assurance, status, spend
// this period against its allocation (Enterprise Edition), last seen, and the identities bound to
// it (identifiers only; the API never sends a secret). Projects and assurance
// are Enterprise, so the Community Edition shows neither (znqr.666).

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
  const isEnterprise = useIsEnterprise();
  const [body, setBody] = useState(null);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState(null);
  const [changing, setChanging] = useState(false);
  const [actionError, setActionError] = useState(null);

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
  const off = switchedOff(agent);
  const canSuspend = agent.can_manage && !agent.awaiting_approval && agent.agent_status === "active" && agent.suspend_in !== "idp";

  // Suspend or resume (znqr.70): the owner, or the project's Lead; not
  // before an administrator has approved the agent. One that AI Studio cannot
  // stop is suspended at its identity provider (SuspendAtProviderNotice).
  const changeStatus = async (suspend) => {
    setChanging(true);
    setActionError(null);
    try {
      setBody(await (suspend ? suspendMyAgent(agent.id) : resumeMyAgent(agent.id)));
    } catch (e) {
      setActionError(errorText(e, suspend ? "Could not suspend the agent" : "Could not resume the agent"));
    } finally {
      setChanging(false);
    }
  };

  return (
    <Container maxWidth="lg" sx={{ py: 3 }}>
      {back}
      <Box sx={{ display: "flex", alignItems: "center", gap: 2, mb: 1 }}>
        <Typography variant="h4">{agent.name}</Typography>
        <MyAgentStatusChip agent={agent} />
        <AwaitingApprovalChip agent={agent} />
        <AdminSuspendedChip agent={agent} />
        {!agent.can_manage && <Chip size="small" label="Read-only" />}
        {canSuspend && (
          <Button
            size="small"
            variant="outlined"
            color="warning"
            disabled={changing}
            onClick={() => changeStatus(true)}
            data-testid="my-agent-suspend"
          >
            Suspend
          </Button>
        )}
        {agent.can_manage && !agent.awaiting_approval && agent.agent_status === "suspended" && !agent.suspended_by_admin && (
          <Button
            size="small"
            variant="outlined"
            disabled={changing}
            onClick={() => changeStatus(false)}
            data-testid="my-agent-resume"
          >
            Resume
          </Button>
        )}
      </Box>
      {actionError && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setActionError(null)}>
          {actionError}
        </Alert>
      )}
      {(body.warnings || []).map((w) => (
        <Alert key={w} severity="warning" sx={{ mb: 2 }} data-testid="my-agent-key-warning">
          {w}
        </Alert>
      ))}
      {agent.description && (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          {agent.description}
        </Typography>
      )}
      {agent.suspended_by_admin && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          An administrator suspended this agent, so its calls are refused. Only an administrator can resume it.
        </Alert>
      )}
      {agent.awaiting_approval ? (
        <Alert severity="info" sx={{ mb: 2 }} data-testid="my-agent-awaiting">
          This agent awaits an administrator's approval, so AI Studio's gateways refuse its calls until it is approved.
        </Alert>
      ) : (
        off && (
          <Alert severity="info" sx={{ mb: 2 }} data-testid="my-agent-off">
            This agent's {off === "app_off" ? "App" : "key"} is switched off, so AI Studio's gateways refuse its calls.
          </Alert>
        )
      )}
      {(agent.awaiting_approval || off) && <NotStopped agent={agent} action={agent.awaiting_approval ? "awaiting_approval" : off} />}
      {canSuspend && agent.suspend_in === "unknown" && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="my-agent-suspend-unknown">
          It is not known whether suspending this agent in AI Studio stops everything it can reach, because what it can reach could not be read.
        </Alert>
      )}
      {canSuspend && !off && <NotStopped agent={agent} action="suspend" />}
      <SuspendAtProviderNotice agent={agent} />
      <Grid container spacing={2} sx={{ mb: 3 }}>
        <Field label="Owner" testId="my-agent-owner">
          {ownerText(agent)}
        </Field>
        {/* Another user's agent leaves out a project the caller is not in,
            so no project there is not "None". */}
        {isEnterprise && (agent.mine || agent.project_id) && (
          <Field label="Project" testId="my-agent-project">
            {agent.project_id ? agent.project_name || `Project ${agent.project_id}` : "None"}
          </Field>
        )}
        <Field label="Agent type">{agent.agent_type || "None"}</Field>
        {/* A minimum stored under an earlier Enterprise license makes the
            Community Edition refuse the agent's calls, so it stays visible. */}
        {(isEnterprise || agent.min_assurance) && (
          <Field label="Minimum assurance required">{agent.min_assurance || "None"}</Field>
        )}
        {body.spend_tracked && (
          <Field label="Spend this period" testId="my-agent-spend">
            {spendText(agent.usage)}
          </Field>
        )}
        <Field label={<LastSeenHeading />} testId="my-agent-last-seen">
          {lastSeenText(agent)}
        </Field>
      </Grid>

      <MyAgentAccess agent={agent} hasBudget={Boolean(body.spend_tracked)} />

      <Typography variant="h6" gutterBottom>
        Identities
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Each of these identifies a call as this agent.{bindings.some((b) => b.switched_off) && " None of them works while its key is switched off."}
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
              {isEnterprise && (
                <TableCell>
                  <AssuranceHeading />
                </TableCell>
              )}
              <TableCell>Approval</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {bindings.map((b) => (
              <TableRow key={`${b.kind}-${b.id}`} data-testid={`my-agent-binding-${b.id}`}>
                <TableCell>{BINDING_KIND_LABELS[b.kind] || b.kind}</TableCell>
                <TableCell sx={{ wordBreak: "break-all" }}>
                  {b.value}
                  {b.switched_off && <Chip size="small" label="Switched off" sx={{ ml: 1 }} />}
                </TableCell>
                <TableCell>{b.tenant_id || "—"}</TableCell>
                {isEnterprise && <TableCell>{assuranceLevelsText(b.assurance_levels)}</TableCell>}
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
