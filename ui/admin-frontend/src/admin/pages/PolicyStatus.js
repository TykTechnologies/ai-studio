import React, { useCallback, useMemo } from "react";
import { useSearchParams } from "react-router-dom";
import { Alert, Button, Chip, MenuItem, Stack, TextField, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import EnterpriseFeatureBadge from "../components/common/EnterpriseFeatureBadge";
import RequirePermission from "../components/rbac/RequirePermission";
import { teamText } from "../components/agent-policies/assignmentText";
import { useAssignedProjects, useAssignedTeams, useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, formatTime } from "../components/coding-agents/format";
import { useEdition } from "../context/EditionContext";
import { policyClientService } from "../services/policyClientService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";

const NONE = [];
const PAGE_SIZES = [10, 25, 50];

const STATES = {
  current: { label: "Current", color: "success", hint: "The client was served the assigned version." },
  pending: { label: "Pending", color: "info", hint: "Another version is assigned, and the client can be expected to ask for it." },
  behind: { label: "Behind", color: "warning", hint: "The client is in use and has not asked for longer than it should." },
  not_in_use: { label: "Not in use", color: "default", hint: "Another version is assigned, and the client has no valid token." },
  unknown: { label: "Unknown", color: "default", hint: "A policy is assigned, but what the client has is not known." },
  none: { label: "No policy", color: "default", hint: "No policy is assigned, and the client was served none." },
};

const pageNumber = (v) => (/^[1-9]\d{0,8}$/.test(v || "") ? Number(v) : 1);

const Details = ({ children }) => (
  <Typography variant="caption" color="text.secondary" component="div">
    {children}
  </Typography>
);

const policyVersion = (ref) =>
  ref ? (
    <>
      {ref.pack_id}
      <Details>{ref.version ? `Version ${ref.version}` : "No version"}</Details>
    </>
  ) : (
    "None"
  );

/** The version of the tool rules a client has: null is that it never asked. */
const rulesVersion = (version) => {
  if (version === null || version === undefined) return "Never fetched";
  return version ? `Version ${version}` : "No rules";
};

/** Which assignment applies to the user of a sign-in. */
const assignedTo = (target, teams) => {
  if (!target) return "";
  if (target.group_id) return `Through team ${teamText(target.group_id, teams)}`;
  if (!target.project_id) return "Studio-wide";
  return target.agent_type ? "For the agent type in the project" : "For the whole project";
};

const Title = () => (
  <TitleBox top="64px">
    <Typography variant="headingXLarge" component="h1">
      Policy status
    </Typography>
  </TitleBox>
);

const PolicyStatusList = () => {
  const catalog = useAgentTypeCatalog();
  // The filters are in the URL, so that a policy can link to its clients.
  const [params, setParams] = useSearchParams();
  const state = Object.hasOwn(STATES, params.get("state")) ? params.get("state") : "";
  const policy = params.get("policy") || "";
  const page = pageNumber(params.get("page"));
  const size = PAGE_SIZES.find((n) => String(n) === params.get("size")) || 25;
  const update = (patch) => {
    const next = Object.entries({ state, policy, size, page: 1, ...patch }).filter(([, v]) => v !== "");
    setParams(new URLSearchParams(next.map(([k, v]) => [k, String(v)])), { replace: true });
  };

  const fetchPage = useCallback(
    () =>
      policyClientService.list({
        page,
        page_size: size,
        ...(state && { state }),
        ...(policy && { pack_id: policy }),
      }),
    [page, size, state, policy],
  );
  const { data, error, reload } = useLoaded(fetchPage);
  const clients = data?.clients || NONE;
  const projects = useAssignedProjects(clients);
  const teams = useAssignedTeams(useMemo(() => clients.map((c) => c.assigned_to || {}), [clients]));
  const projectNames = useMemo(() => new Map(projects.map((p) => [p.id, p.name])), [projects]);

  const columns = [
    {
      field: "user",
      headerName: "User",
      renderCell: (c) => (
        <>
          {c.user_name || c.user_email || `User ${c.user_id}`}
          {c.user_name && c.user_email && <Details>{c.user_email}</Details>}
        </>
      ),
    },
    { field: "agent_type", headerName: "Agent type", renderCell: (c) => agentTypeName(c.agent_type, catalog) },
    {
      field: "project_id",
      headerName: "Project",
      renderCell: (c) => (c.project_id ? projectNames.get(c.project_id) || `Project ${c.project_id}` : "–"),
    },
    {
      field: "assigned",
      headerName: "Assigned",
      renderCell: (c) => (
        <>
          {policyVersion(c.assigned)}
          <Details>{assignedTo(c.assigned_to, teams)}</Details>
        </>
      ),
    },
    {
      field: "served",
      headerName: "Last served",
      renderCell: (c) => (c.served_at ? policyVersion(c.served) : "Never"),
    },
    {
      field: "state",
      headerName: "State",
      renderCell: (c) => (
        <>
          <Chip size="small" variant="outlined" color={STATES[c.state]?.color || "default"} label={STATES[c.state]?.label || c.state} />
          {/* The note says it better for unknown; for the others it adds to the hint. */}
          {!(c.note && c.state === "unknown") && <Details>{STATES[c.state]?.hint}</Details>}
          {c.note && <Details>{c.note}</Details>}
        </>
      ),
    },
    {
      field: "tool_rules",
      headerName: "Tool rules",
      renderCell: (c) => (
        <>
          {rulesVersion(c.rules_version)}
          <Details>{c.last_upload_at ? `Last decisions sent ${formatTime(c.last_upload_at)}` : "No decisions sent"}</Details>
        </>
      ),
    },
    { field: "last_seen_at", headerName: "Last seen", renderCell: (c) => formatTime(c.last_seen_at) },
  ];

  return (
    <>
      <Title />
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Which policy version Studio last served to each sign-in of Claude Code and Codex. It does not show what the
          client enforces. Clients that do not sign in to Studio are not listed.
        </Typography>
        <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap", alignItems: "center" }}>
          <TextField select size="small" label="State" value={state} onChange={(e) => update({ state: e.target.value })} sx={{ minWidth: 180 }} SelectProps={{ displayEmpty: true }} InputLabelProps={{ shrink: true }}>
            <MenuItem value="">All</MenuItem>
            {Object.entries(STATES).map(([value, { label }]) => (
              <MenuItem key={value} value={value}>
                {label}
              </MenuItem>
            ))}
          </TextField>
          {policy && <Chip label={`Policy: ${policy}`} onDelete={() => update({ policy: "" })} />}
        </Stack>
        {error && (
          <Alert
            severity="error"
            sx={{ mb: 2 }}
            action={
              <Button color="inherit" size="small" onClick={reload}>
                Reload
              </Button>
            }
          >
            {apiError(error, "Could not load the policy status.")}
          </Alert>
        )}
        {(data || !error) && (
          <DataTable
            ariaLabel="Policy status"
            columns={columns}
            data={clients}
            loading={!data}
            emptyMessage={state || policy ? "No sign-ins match the filters" : "No sign-ins yet"}
            pagination={{
              page,
              pageSize: size,
              totalPages: data?.totalPages || 1,
              onPageChange: (_, p) => update({ page: p }),
              onPageSizeChange: (e) => update({ size: e.target.value }),
            }}
          />
        )}
      </ContentBox>
    </>
  );
};

// The policy version each coding agent was served (TAS-102, Enterprise). The
// route needs policy-packs:read; the list names users, so its API needs
// users:read too. The Community Edition shows the upgrade panel without asking
// the API.
const PolicyStatus = () => {
  const { isEnterprise } = useEdition();
  if (!isEnterprise) {
    return (
      <>
        <Title />
        <ContentBox>
          <EnterpriseFeatureBadge
            feature="Policy status"
            description="See which policy version each sign-in of Claude Code and Codex was last served."
          />
        </ContentBox>
      </>
    );
  }
  return (
    <RequirePermission permission={P.USERS_READ}>
      <PolicyStatusList />
    </RequirePermission>
  );
};

export default PolicyStatus;
