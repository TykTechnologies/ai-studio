import React, { useCallback, useState } from "react";
import { Link as RouterLink, useParams } from "react-router-dom";
import { Alert, Box, Button, Chip, CircularProgress, Grid, Link, Stack, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, formatTime } from "../components/coding-agents/format";
import { callReason, tracePath } from "../components/coding-agents/traceLinks";
import { Details, Reasons, useIntegrityActions } from "../components/integrity/integrityParts";
import { COMBINED, KINDS, changedInSession, hides, notWatchedText, sessionCount, subjectName, userName } from "../components/integrity/integrityText";
import VersionContent from "../components/integrity/VersionContent";
import { usePermissions } from "../context/PermissionsContext";
import { integrityService } from "../services/integrityService";
import { ContentBox, FieldLabel, FieldValue, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";

const Field = ({ label, children }) => (
  <Grid item xs={12} sm={6} md={4}>
    <FieldLabel>{label}</FieldLabel>
    <FieldValue component="div">{children}</FieldValue>
  </Grid>
);

const Heading = ({ children }) => (
  <Typography variant="headingMedium" component="h2" sx={{ mt: 4, mb: 1 }}>
    {children}
  </Typography>
);

const Sessions = ({ alert, catalog }) => {
  const [page, setPage] = useState(1);
  const [size, setSize] = useState(25);
  const fetch = useCallback(() => integrityService.sessions(alert.id, { page, page_size: size }), [alert.id, page, size]);
  const { data, error, reload } = useLoaded(fetch);
  if (error) {
    return (
      <Alert severity="error" action={<Button color="inherit" size="small" onClick={reload}>Reload</Button>}>
        {apiError(error, "Could not load the sessions.")}
      </Alert>
    );
  }
  const columns = [
    {
      field: "session_id",
      headerName: "Session",
      renderCell: (s) => (
        <>
          {s.coding_session_id ? (
            <Link component={RouterLink} to={`/admin/coding-sessions/${s.coding_session_id}`}>
              {s.session_id}
            </Link>
          ) : (
            s.session_id || "No session"
          )}
          {s.agent_session_id && (
            <div>
              <Link component={RouterLink} variant="caption" to={tracePath(s.agent_session_id, s.agent_span_id)}>
                Open trace
              </Link>
            </div>
          )}
          {s.trace_missing_reason && <Details>{callReason(s.trace_missing_reason).text}</Details>}
        </>
      ),
    },
    { field: "user", headerName: "User", renderCell: (s) => userName(s.user) || "Unknown user" },
    { field: "agent_type", headerName: "Agent", renderCell: (s) => agentTypeName(s.agent_type, catalog) },
    { field: "app_id", headerName: "App", renderCell: (s) => `App ${s.app_id}` },
    {
      field: "seen_at",
      headerName: "Seen",
      renderCell: (s) => (
        <>
          {formatTime(s.seen_at)}
          {s.hiding_path && <Details>Its path hides text</Details>}
          {s.confidence && s.confidence !== "high" && <Details>May be text that somebody pasted, and not the file</Details>}
        </>
      ),
    },
  ];
  return (
    <DataTable
      ariaLabel="Sessions"
      columns={columns}
      data={(data?.rows || []).map((s) => ({ ...s, id: `${s.app_id} ${s.user?.id} ${s.session_id}` }))}
      loading={!data}
      emptyMessage="No sessions are kept. They are deleted when they are older than agent traces are kept, or when their traces are erased."
      pagination={{
        page,
        pageSize: size,
        totalPages: Math.max(1, Math.ceil((data?.total || 0) / size)),
        onPageChange: (_, p) => setPage(p),
        onPageSizeChange: (e) => {
          setSize(e.target.value);
          setPage(1);
        },
      }}
    />
  );
};

// An integrity alert (TAS-111): what changed, who saw it, and approving it.
const IntegrityAlertDetail = () => {
  const { id } = useParams();
  const canWrite = usePermissions().can(P.AGENT_INTEGRITY_WRITE);
  const catalog = useAgentTypeCatalog();
  const fetch = useCallback(() => integrityService.alert(id), [id]);
  const { data: alert, error, reload } = useLoaded(fetch);
  const { approve, watch, dialog, error: failed } = useIntegrityActions(reload);

  if (error && !alert) {
    return (
      <ContentBox>
        <Alert severity="error" action={<Button color="inherit" size="small" component={RouterLink} to="/admin/integrity-alerts">All alerts</Button>}>
          {error?.response?.status === 404 ? "This alert does not exist any more." : apiError(error, "Could not load the alert.")}
        </Alert>
      </ContentBox>
    );
  }
  if (!alert) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
        <CircularProgress aria-label="Loading" />
      </Box>
    );
  }
  const open = alert.status === "open";
  const compare = !!alert.previous_version_id || changedInSession(alert);
  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          {subjectName(alert)}
        </Typography>
        {canWrite && (
          <Stack direction="row" spacing={1}>
            {alert.watch && (
              <Button variant="outlined" onClick={() => watch(alert, alert.version_id, !alert.watch.watched)}>
                {alert.watch.watched ? "Stop watching" : "Watch"}
              </Button>
            )}
            {open && (
              <Button variant="contained" onClick={() => approve(alert, () => integrityService.approveAlert(alert))}>
                Approve
              </Button>
            )}
          </Stack>
        )}
      </TitleBox>
      <ContentBox>
        {failed && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {failed}
          </Alert>
        )}
        {open && hides(alert.flags) && (
          <Alert severity="error" sx={{ mb: 2 }}>
            This {alert.kind === "instruction_file" ? "file" : "definition"} hides text from people who read it. The agent gets it.
          </Alert>
        )}
        {alert.flags.includes(COMBINED) && (
          <Alert severity="info" sx={{ mb: 2 }}>
            The agent sends all its instruction files as one text, so AI Studio cannot name the file. Approving covers the whole set.
          </Alert>
        )}
        <Grid container spacing={2}>
          <Field label="Status">
            <Chip size="small" color={open ? "warning" : "success"} label={open ? "Open" : "Approved"} />
            {alert.closed_at && (
              <Details>
                {formatTime(alert.closed_at)}
                {alert.closed_by && `, by ${userName(alert.closed_by)}`}
              </Details>
            )}
          </Field>
          <Field label="Reason">{alert.flags.length || alert.previous_version_id ? <Reasons of={alert} /> : "–"}</Field>
          <Field label="Kind">{KINDS[alert.kind]}</Field>
          {alert.display_server && <Field label="MCP server">{alert.display_server}</Field>}
          <Field label="Agent">{alert.agent_types.map((t) => agentTypeName(t, catalog)).join(", ") || "–"}</Field>
          <Field label="Namespace">{alert.namespace}</Field>
          <Field label="First seen">{formatTime(alert.first_seen_at)}</Field>
          <Field label="Last seen">{formatTime(alert.last_seen_at)}</Field>
          <Field label="Sessions">{sessionCount(alert)}</Field>
          {notWatchedText(alert.watch) && <Field label="Watching">{notWatchedText(alert.watch)}</Field>}
        </Grid>
        <Heading>{compare ? "What changed" : "Text"}</Heading>
        <VersionContent key={`text ${alert.id}`} alertId={alert.id} kind={alert.kind} compare={compare} />
        <Heading>Sessions</Heading>
        <Sessions key={`sessions ${alert.id}`} alert={alert} catalog={catalog} />
      </ContentBox>
      {dialog}
    </>
  );
};

export default IntegrityAlertDetail;
