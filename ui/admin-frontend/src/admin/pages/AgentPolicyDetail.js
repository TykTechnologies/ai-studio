import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink, useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { Alert, Box, Chip, CircularProgress, Link, Tab, Tabs, Typography } from "@mui/material";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import DataTable from "../components/common/DataTable";
import MachinePackDialog from "../components/agent-policies/MachinePackDialog";
import PolicyAssignments from "../components/agent-policies/PolicyAssignments";
import PolicyDialog from "../components/agent-policies/PolicyDialog";
import PolicyRollout from "../components/agent-policies/PolicyRollout";
import { assignmentText, teamsText } from "../components/agent-policies/assignmentText";
import { inForceMessage } from "../components/agent-policies/inForceMessage";
import { fetchPolicy, useAssignedProjects, useLoaded, useTeams } from "../components/agent-policies/useAgentPolicies";
import usePolicyConfirmation from "../components/agent-policies/usePolicyConfirmation";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { apiError, formatTime } from "../components/coding-agents/format";
import { agentPolicyService } from "../services/agentPolicyService";
import { ContentBox, DangerButton, SecondaryLinkButton, SecondaryOutlineButton, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { useEdition } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";

const NONE = [];
const TABS = { policy: "Policy", versions: "Versions", assignments: "Assignments" };

/** One published version as JSON. */
const VersionDocument = ({ id, version }) => {
  const fetchVersion = useCallback(() => agentPolicyService.version(id, version), [id, version]);
  const { data, error } = useLoaded(fetchVersion);
  if (error) return <Alert severity="error">{apiError(error, `Could not load version ${version}.`)}</Alert>;
  if (!data) return <CircularProgress size={24} />;
  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1, wordBreak: "break-all" }}>
        Version {data.version}, published {formatTime(data.published_at)}. Checksum {data.checksum}
      </Typography>
      <Box
        component="pre"
        data-testid="policy-document"
        sx={{ m: 0, p: 2, bgcolor: "background.default", borderRadius: 1, overflow: "auto", fontSize: 13 }}
      >
        {JSON.stringify(data.policy, null, 2)}
      </Box>
    </>
  );
};

// One policy: the version in force, all versions, and rolling back to one.
const AgentPolicyDetail = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const location = useLocation();
  const { can } = usePermissions();
  const { isEnterprise } = useEdition();
  const catalog = useAgentTypeCatalog();
  const load = useCallback(() => fetchPolicy(id), [id]);
  const { data, error, reload } = useLoaded(load);
  // In the URL, so that other pages can link to a tab.
  const [params, setParams] = useSearchParams();
  const tab = Object.hasOwn(TABS, params.get("tab")) ? params.get("tab") : "policy";
  const [shown, setShown] = useState("");
  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [rollingBack, setRollingBack] = useState(null);
  const [packing, setPacking] = useState(null);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState(null);
  const confirmation = usePolicyConfirmation();
  const assigned = data?.assignments || NONE;
  const projects = useAssignedProjects(assigned);
  const rollout = data?.rollout;
  const teams = useTeams(Boolean(rollout) || assigned.some((a) => a.group_id));

  useEffect(() => {
    setShown("");
    setMessage(null);
  }, [id]);

  // The editor's message after publishing, once.
  useEffect(() => {
    if (!location.state?.message) return;
    setMessage(location.state.message);
    navigate(location.pathname + location.search, { replace: true });
  }, [location, navigate]);

  const back = (
    <SecondaryLinkButton startIcon={<ArrowBackIcon />} onClick={() => navigate("/admin/agent-policies")}>
      Back to agent policies
    </SecondaryLinkButton>
  );
  if (!data) {
    return (
      <>
        <TitleBox top="64px">
          <Typography variant="headingXLarge" component="h1">
            Agent policy
          </Typography>
          {back}
        </TitleBox>
        <ContentBox>
          {error ? <Alert severity="error">{apiError(error, "Could not load the policy.")}</Alert> : <CircularProgress />}
        </ContentBox>
      </>
    );
  }
  const { policy, versions } = data;
  const places = assigned.map((a) => assignmentText(a, catalog, projects, teams));

  const remove = async () => {
    setDeleting(false);
    setMessage(null);
    try {
      await agentPolicyService.remove(id);
      navigate("/admin/agent-policies");
    } catch (err) {
      setMessage({ severity: "error", lines: [apiError(err, "Could not delete the policy.")] });
    }
  };

  const rollback = async () => {
    const version = rollingBack;
    setRollingBack(null);
    setMessage(null);
    setBusy(true);
    try {
      const done = await confirmation.run((confirmed) => agentPolicyService.rollback(id, version, confirmed));
      if (!done) return;
      setMessage(inForceMessage(done, catalog));
      await reload();
    } catch (err) {
      setMessage({ severity: "error", lines: [apiError(err, `Could not roll back to version ${version}.`)] });
    } finally {
      setBusy(false);
    }
  };

  const columns = [
    {
      field: "version",
      headerName: "Version",
      renderCell: (v) => (
        <>
          {v.version} {v.version === policy.current_version && <Chip size="small" color="success" label="Current" />}
          {v.version === rollout?.version && <Chip size="small" color="info" label="For some teams" />}
        </>
      ),
    },
    { field: "published_at", headerName: "Published", renderCell: (v) => formatTime(v.published_at) },
    { field: "checksum", headerName: "Checksum", renderCell: (v) => <code>{v.checksum.slice(0, 12)}</code> },
  ];
  const versionActions = (v) => [
    { key: "view", label: "View", onClick: () => setShown(v.version) },
    ...(can(P.POLICY_PACKS_PUBLISH)
      ? [
          {
            key: "rollback",
            label: "Roll back to this version",
            disabled: busy || v.version === policy.current_version || v.version === rollout?.version,
            onClick: () => setRollingBack(v.version),
          },
          ...(isEnterprise
            ? [{ key: "machine-pack", label: "Files for managed machines", onClick: () => setPacking(v.version) }]
            : []),
        ]
      : []),
  ];

  return (
    <>
      <TitleBox top="64px">
        <Box>
          <Typography variant="headingXLarge" component="h1">
            {policy.name}
          </Typography>
          <Typography variant="body2" color="text.secondary">
            {policy.id}
          </Typography>
        </Box>
        <Box sx={{ display: "flex", gap: 1 }}>
          {back}
          {can(P.POLICY_PACKS_WRITE) && (
            <SecondaryOutlineButton onClick={() => setEditing(true)}>Edit details</SecondaryOutlineButton>
          )}
          {can(P.POLICY_PACKS_PUBLISH) && (
            <SecondaryOutlineButton onClick={() => navigate(`/admin/agent-policies/${encodeURIComponent(id)}/edit`)}>
              Edit policy
            </SecondaryOutlineButton>
          )}
          {can(P.POLICY_PACKS_DELETE) && <DangerButton onClick={() => setDeleting(true)}>Delete</DangerButton>}
        </Box>
      </TitleBox>
      <ContentBox>
        {policy.description && (
          <Typography variant="body2" sx={{ mb: 2, whiteSpace: "pre-line" }}>
            {policy.description}
          </Typography>
        )}
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }} data-testid="policy-assigned">
          {places.length > 0 ? `Assigned to: ${places.join("; ")}.` : "Not assigned, so no agent gets it."}
          {isEnterprise && can(P.USERS_READ) && (
            <>
              {" "}
              <Link component={RouterLink} to={`/admin/policy-status?policy=${encodeURIComponent(id)}`}>
                Policy status
              </Link>
            </>
          )}
        </Typography>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {apiError(error, "Could not load the policy again.")}
          </Alert>
        )}
        {message && (
          <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
            {message.lines.map((line) => (
              <div key={line}>{line}</div>
            ))}
          </Alert>
        )}
        {rollout && (
          <PolicyRollout
            policy={policy}
            rollout={rollout}
            teams={teams}
            onEnded={(result) => {
              setMessage(result);
              reload();
            }}
          />
        )}
        <Tabs value={tab} onChange={(_, value) => setParams({ tab: value }, { replace: true })} sx={{ mb: 3 }}>
          {Object.entries(TABS).map(([value, label]) => (
            <Tab key={value} value={value} label={label} />
          ))}
        </Tabs>
        {tab === "policy" &&
          (policy.current_version ? (
            <VersionDocument id={id} version={policy.current_version} />
          ) : (
            <Alert severity="info">No version is published yet.</Alert>
          ))}
        {tab === "versions" && (
          <>
            <DataTable
              ariaLabel="Versions"
              columns={columns}
              data={versions}
              rowKey="version"
              getRowLabel={(v) => `version ${v.version}`}
              emptyMessage="No version is published yet."
              actions={versionActions}
            />
            {shown && (
              <Box sx={{ mt: 3 }}>
                <VersionDocument id={id} version={shown} />
              </Box>
            )}
          </>
        )}
        {tab === "assignments" && (
          <PolicyAssignments
            policy={policy}
            assignments={assigned}
            catalog={catalog}
            projects={projects}
            teams={teams}
            onChanged={(result) => {
              setMessage(result);
              reload();
            }}
          />
        )}
      </ContentBox>
      {editing && (
        <PolicyDialog
          policy={policy}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            reload();
          }}
        />
      )}
      {packing && (
        <MachinePackDialog policy={policy} version={packing} catalog={catalog} onClose={() => setPacking(null)} />
      )}
      <ConfirmationDialog
        open={Boolean(rollingBack)}
        title={`Roll back to version ${rollingBack}`}
        message={
          (places.length > 0
            ? `Version ${rollingBack} replaces version ${policy.current_version} for: ${places.join("; ")}.`
            : `Version ${rollingBack} replaces version ${policy.current_version}. The policy is not assigned, so nothing changes for agents.`) +
          (rollout
            ? ` It also ends the rollout of version ${rollout.version}: ${teamsText(rollout.group_ids, teams)} get version ${rollingBack} too.`
            : "")
        }
        buttonLabel="Roll back"
        onConfirm={rollback}
        onCancel={() => setRollingBack(null)}
        iconName="hexagon-exclamation"
        iconColor="background.iconWarningDefault"
        borderColor="border.neutralDefault"
      />
      <ConfirmationDialog
        open={deleting}
        title="Delete policy"
        message={`Delete "${policy.name}" and all its versions? If it had any, its ID cannot be used again.`}
        buttonLabel="Delete policy"
        onConfirm={remove}
        onCancel={() => setDeleting(false)}
        iconName="hexagon-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
      {confirmation.dialog}
    </>
  );
};

export default AgentPolicyDetail;
