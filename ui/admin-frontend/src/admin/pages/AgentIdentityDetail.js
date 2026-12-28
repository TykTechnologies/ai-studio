import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink, useParams, useNavigate } from "react-router-dom";
import { Alert, Box, CircularProgress, Divider, Grid, Link, Typography } from "@mui/material";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import EditIcon from "@mui/icons-material/Edit";
import apiClient from "../utils/apiClient";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import { ManagedBadge, ManagedLock, useManagedDetail } from "../components/common/ExternallyManaged";
import FeedbackSnackbar, { useFeedbackSnackbar } from "../components/common/FeedbackSnackbar";
import EditAgentDialog from "../components/agent-identities/EditAgentDialog";
import { subjectAssertionText } from "../components/agent-identities/SubjectAssertionFields";
import LastSeenHeading from "../components/agent-identities/LastSeenHeading";
import AgentApproval from "../components/agent-identities/AgentApproval";
import { ManagedByProjectBanner, isMemberApp } from "../components/apps/AppProject";
import AgentBindings from "../components/agent-identities/AgentBindings";
import AgentEffectivePermissions from "../components/agent-identities/AgentEffectivePermissions";
import AgentMCPGovernanceNotice from "../components/agent-identities/AgentMCPGovernanceNotice";
import { lastSeenText, money, spendAmount, spendPercent } from "../components/agent-identities/agentFormat";
import { AgentStatusChip } from "./AgentIdentities";
import { useIsEnterprise } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";
import { P } from "../rbac/permissions";
import { useWorkspaceAccess } from "../components/workspaces/workspaceFields";
import { TitleBox, ContentBox, PrimaryButton, SecondaryLinkButton, SecondaryOutlineButton, DangerButton } from "../styles/sharedStyles";
import {
  LAST_SEEN_DAYS,
  errorDetail,
  getAgentApp,
  getBudgetUsage,
  getLastSeen,
  setAgentStatus,
} from "../services/agentIdentityService";

// One agent App (TAS-118): owner, project, type and assurance, the status
// actions, spend against its allocation and last seen from the App's
// analytics, and its identity bindings.

// The actions an agent in each status offers. Revoked is final. One awaiting
// approval is approved or rejected (AgentApproval), nothing else.
export const actionsFor = (status, awaitingApproval = false) =>
  awaitingApproval
    ? []
    : {
        active: ["suspend", "revoke"],
        suspended: ["reactivate", "revoke"],
      }[status] || [];

// An agent its owner suspended can still be suspended here, so that only an
// administrator resumes it. A project's agent follows its membership.
const ADMIN_HOLD_FLAG = "agent_suspended_by_admin";
const canHold = (at) =>
  at.agent_status === "suspended" && !at.managed_by_project && !at.metadata?.governance_flags?.[ADMIN_HOLD_FLAG];

const ACTION_TEXT = {
  suspend: {
    label: "Suspend",
    title: "Suspend agent",
    message: "Calls made as this agent are refused until it is reactivated. Its key is switched off and its token client is taken off the edges.",
  },
  hold: {
    label: "Block resume",
    title: "Block the owner from resuming this agent",
    message: "The agent is already suspended. After this, only an administrator can reactivate it.",
  },
  reactivate: {
    label: "Reactivate",
    title: "Reactivate agent",
    message: "Calls made as this agent are accepted again. A key switched off by hand stays off.",
  },
  revoke: {
    label: "Revoke",
    title: "Revoke agent",
    message: "Revoking is final: this agent can never be reactivated. Create a new agent to replace it.",
  },
  // An agent whose generated key awaits approval.
  reject: {
    label: "Reject",
    title: "Reject this agent?",
    message:
      "Rejecting revokes the agent permanently: it can never be approved or reactivated. If it was in use and only its key was switched off, cancel and choose Approve, which switches the key on again.",
  },
};

// The status action behind each of these; any other is its own.
const STATUS_ACTION = { hold: "suspend", reject: "revoke" };

// Said after a status change: the admin must know whether the gateways still
// serve the agent. "Block resume" changes nothing for them.
const DONE_TEXT = {
  suspend: "Agent suspended. Connected Microgateways refuse its calls within seconds, without a push.",
  reactivate: "Agent reactivated. Connected Microgateways follow within seconds, without a push.",
  revoke: "Agent revoked. Connected Microgateways refuse its calls within seconds, without a push.",
  approve: "Agent approved. Connected Microgateways accept its calls within seconds, without a push.",
  reject: "Agent rejected.",
  stillAwaiting: "The suspension is lifted. The agent still awaits approval.",
};

const Field = ({ label, children }) => (
  <Grid item xs={12} sm={6} md={4}>
    <Typography variant="bodySmallDefault" color="text.defaultSubdued">
      {label}
    </Typography>
    <Typography variant="bodyLargeDefault" component="div">
      {children}
    </Typography>
  </Grid>
);

const AgentIdentityDetail = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const isEnterprise = useIsEnterprise();
  const { can, isFullAdmin } = usePermissions();
  const { canOn } = useWorkspaceAccess();
  const [app, setApp] = useState(null);
  const [notFound, setNotFound] = useState(false);
  const [owner, setOwner] = useState(null);
  const [project, setProject] = useState(null);
  const [usage, setUsage] = useState(null);
  const [lastSeen, setLastSeen] = useState(undefined);
  const [error, setError] = useState("");
  const [warnings, setWarnings] = useState([]);
  const [pending, setPending] = useState(null);
  const [editing, setEditing] = useState(false);
  // Counts changes of the bindings: the approval banner names the pending
  // ones, so it is loaded anew after each.
  const [bindingChanges, setBindingChanges] = useState(0);
  const { notify, snackbarProps } = useFeedbackSnackbar();
  const { managedBy, locked: managedLocked } = useManagedDetail(app);

  const canAnalytics = can(P.ANALYTICS_READ);
  const canLogs = can(P.PROXY_LOGS_READ);
  const canTraces = isEnterprise && can(P.TRACES_READ);
  // The preview reads the user's entitlements.
  const canUsers = can(P.USERS_READ);

  const load = useCallback(async () => {
    try {
      setApp(await getAgentApp(id));
      setNotFound(false);
    } catch (e) {
      if (e?.response?.status === 404) setNotFound(true);
      else setError(errorDetail(e, "Failed to load the agent"));
    }
  }, [id]);

  useEffect(() => {
    load();
  }, [load]);

  const userId = app?.attributes?.user_id;
  const projectId = app?.attributes?.project_id;
  useEffect(() => {
    if (!userId) return;
    apiClient
      .get(`/users/${userId}`)
      .then((r) => setOwner(r.data?.data?.attributes?.name || r.data?.data?.attributes?.email))
      .catch(() => setOwner(null));
  }, [userId]);
  useEffect(() => {
    if (!projectId || !isEnterprise) return;
    apiClient
      .get(`/projects/${projectId}`)
      .then((r) => setProject(r.data?.data?.attributes?.name))
      .catch(() => setProject(null));
  }, [projectId, isEnterprise]);
  // Spend against a budget is Enterprise: elsewhere the API reports 0.
  useEffect(() => {
    if (isEnterprise && canAnalytics) getBudgetUsage(id).then(setUsage).catch(() => setUsage(null));
  }, [id, isEnterprise, canAnalytics]);
  useEffect(() => {
    // Last seen comes with the analytics activity, and needs proxy-log read.
    if (canAnalytics && canLogs) getLastSeen(id).then(setLastSeen).catch(() => setLastSeen(null));
  }, [id, canAnalytics, canLogs]);

  const confirm = async () => {
    const action = pending;
    setPending(null);
    setError("");
    setWarnings([]);
    try {
      const res = await setAgentStatus(id, STATUS_ACTION[action] || action);
      setWarnings(res.warnings);
      setApp(res.app);
      // Suspended before it was approved, it awaits approval again.
      const done = action === "reactivate" && res.app.attributes.awaiting_approval ? "stillAwaiting" : action;
      if (DONE_TEXT[done]) notify(DONE_TEXT[done]);
    } catch (e) {
      setError(errorDetail(e, `Failed to ${action} the agent`));
    }
  };

  if (notFound) return <Typography sx={{ p: 3 }}>Agent not found</Typography>;
  if (!app) return error ? <Alert severity="error">{error}</Alert> : <CircularProgress />;
  const at = app.attributes;
  if (at.kind !== "agent") {
    return (
      <Alert severity="info" sx={{ m: 3 }}>
        This App is not an agent. <Link component={RouterLink} to={`/admin/apps/${app.id}`}>Open the App</Link>
      </Alert>
    );
  }
  const canPublish = canOn(at.workspace_id, P.APPS_PUBLISH);
  const canWrite = canOn(at.workspace_id, P.APPS_WRITE);

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
          <Typography variant="headingXLarge">{at.name}</Typography>
          <AgentStatusChip attributes={at} />
          <ManagedBadge managedBy={managedBy} />
        </Box>
        <Box sx={{ display: "flex", gap: 1 }}>
          {/* A project's member agent changes only through its project, but
              for the users it may name, which a full administrator sets. */}
          {canWrite && at.agent_status !== "revoked" && (!isMemberApp(at) || isFullAdmin) && (
            <ManagedLock locked={managedLocked} managedBy={managedBy}>
              <SecondaryOutlineButton startIcon={<EditIcon />} onClick={() => setEditing(true)}>
                Edit agent
              </SecondaryOutlineButton>
            </ManagedLock>
          )}
          {canPublish &&
            [...(canHold(at) ? ["hold"] : []), ...actionsFor(at.agent_status, at.awaiting_approval)].map((action) => {
              const Button = action === "reactivate" ? PrimaryButton : DangerButton;
              return (
                <Button key={action} variant="contained" onClick={() => setPending(action)}>
                  {ACTION_TEXT[action].label}
                </Button>
              );
            })}
          <SecondaryLinkButton startIcon={<ArrowBackIcon />} onClick={() => navigate("/admin/agent-identities")}>
            Back to agents
          </SecondaryLinkButton>
        </Box>
      </TitleBox>
      <ContentBox>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError("")}>
            {error}
          </Alert>
        )}
        <ManagedByProjectBanner attributes={at} />
        {at.awaiting_approval && (
          <AgentApproval
            key={bindingChanges}
            app={app}
            canPublish={canPublish}
            canWrite={canWrite}
            canDelete={canOn(at.workspace_id, P.APPS_DELETE)}
            onApproved={() => {
              notify(DONE_TEXT.approve);
              load();
            }}
            onRejectKey={() => setPending("reject")}
            onRejected={() => {
              if (!isMemberApp(at)) {
                navigate("/admin/agent-identities", { state: { snackbar: { message: "Agent rejected and deleted", severity: "success" } } });
                return;
              }
              notify(DONE_TEXT.reject);
              load();
            }}
          />
        )}
        {warnings.map((w, i) => (
          <Alert key={i} severity="warning" sx={{ mb: 2 }} data-testid="agent-key-warning">
            {w}
          </Alert>
        ))}
        <Grid container spacing={2} sx={{ mb: 3 }}>
          <Field label="Owner">{owner || `User ${at.user_id}`}</Field>
          {isEnterprise && (
            <Field label="Project">
              {at.project_id ? project || `Project ${at.project_id}` : "None"}
              {at.owner_type === "project" ? " (owns this agent)" : ""}
            </Field>
          )}
          <Field label="Agent type">{at.agent_type || "None"}</Field>
          {/* A minimum stored under an earlier Enterprise license makes the
              Community Edition refuse the agent's calls: Edit agent clears it. */}
          {(isEnterprise || at.min_assurance) && (
            <Field label="Minimum assurance required">{at.min_assurance || "None"}</Field>
          )}
          <Field label="Users it may name">{subjectAssertionText(at)}</Field>
          {isEnterprise && canAnalytics && (
            <Field label="Spend this period">
              <span data-testid="agent-spend">
                {usage ? `${spendAmount(usage)} of ${money(usage.monthly_budget, usage.currency)}` : "-"}
                {spendPercent(usage)}
              </span>
            </Field>
          )}
          {canAnalytics && canLogs && (
            <Field label={<LastSeenHeading />}>
              <span data-testid="agent-last-seen">
                {lastSeenText(lastSeen, LAST_SEEN_DAYS)}
              </span>
            </Field>
          )}
        </Grid>
        <Box sx={{ display: "flex", gap: 3, mb: 3 }}>
          <Link component={RouterLink} to={`/admin/apps/${app.id}`}>
            App details and recent requests
          </Link>
          {canTraces && (
            <Link component={RouterLink} to={`/admin/agent-sessions?app=${app.id}`}>
              Traces
            </Link>
          )}
        </Box>
        <Divider sx={{ mb: 3 }} />
        <AgentBindings
          app={app}
          isEnterprise={isEnterprise}
          canWrite={canWrite && at.agent_status !== "revoked"}
          onChanged={() => {
            setBindingChanges((n) => n + 1);
            // It may await approval no longer.
            load();
          }}
        />
        {canUsers && (
          <>
            <Divider sx={{ my: 3 }} />
            <AgentEffectivePermissions app={app} />
          </>
        )}
      </ContentBox>
      {editing && (
        <EditAgentDialog
          isFullAdmin={isFullAdmin}
          app={app}
          isEnterprise={isEnterprise}
          onClose={() => setEditing(false)}
          onSaved={(saved) => {
            setApp(saved);
            setEditing(false);
            notify("Agent updated");
          }}
        />
      )}
      <FeedbackSnackbar {...snackbarProps} />
      <ConfirmationDialog
        open={Boolean(pending)}
        title={pending ? ACTION_TEXT[pending].title : ""}
        message={
          ["suspend", "revoke", "reject"].includes(pending) ? (
            <>
              {ACTION_TEXT[pending].message}
              <AgentMCPGovernanceNotice servers={app?.attributes?.mcp_servers} action={STATUS_ACTION[pending] || pending} />
            </>
          ) : pending ? (
            ACTION_TEXT[pending].message
          ) : (
            ""
          )
        }
        buttonLabel={pending ? ACTION_TEXT[pending].label : ""}
        primaryButtonComponent={pending === "reactivate" ? "primary" : "danger"}
        onConfirm={confirm}
        onCancel={() => setPending(null)}
        data-testid="agent-status-dialog"
      />
    </>
  );
};

export default AgentIdentityDetail;
