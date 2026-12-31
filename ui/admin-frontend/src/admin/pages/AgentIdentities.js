import React, { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Box, Chip, MenuItem, TextField, Typography } from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import apiClient from "../utils/apiClient";
import { AGENT_APP_OFF_LABEL } from "../../utils/appStatus";
import DataTable from "../components/common/DataTable";
import Can from "../components/rbac/Can";
import EmptyStateWidget from "../components/common/EmptyStateWidget";
import TokenClientIdentity from "../components/token-auth/TokenClientIdentity";
import useListQuery from "../hooks/useListQuery";
import { useIsEnterprise } from "../context/EditionContext";
import { TitleBox, ContentBox, PrimaryButton } from "../styles/sharedStyles";
import { listProjects } from "../services/projectsService";
import {
  AGENT_STATUSES,
  ASSURANCE_LEVELS,
  AWAITING_APPROVAL,
  AWAITING_APPROVAL_LABEL,
  LAST_SEEN_DAYS,
  getAppActivity,
  listAgentApps,
} from "../services/agentIdentityService";
import { lastSeenText, money, spendAmount, spendPercent } from "../components/agent-identities/agentFormat";
import LastSeenHeading from "../components/agent-identities/LastSeenHeading";
import { usePermissions } from "../context/PermissionsContext";
import { P } from "../rbac/permissions";
import { GROUP_BY, groupLabel, groupStarts, listSort } from "../components/agent-identities/agentGroups";
import { useWorkspaceFilter, WorkspaceFilter } from "../components/workspaces/workspaceFields";

// Agents (TAS-118): agent Apps (Apps of kind agent), filtered by status,
// type, assurance, owner and project and grouped by agent type or project.
// Paging and grouping are server-side, so a project with hundreds of agents
// pages like any list. Projects and assurance are Enterprise only. Not the
// Managed Agents plugin feature (/admin/agents).

export const STATUS_COLORS = { active: "success", suspended: "warning", revoked: "error" };

// The agent's status, or that it awaits approval: it is then stored as active
// (a user's agent) or suspended (a project's), and is neither. Nor is an agent
// active whose App is switched off: every call it makes is refused.
export const AgentStatusChip = ({ attributes }) => {
  if (attributes.awaiting_approval) return <Chip label={AWAITING_APPROVAL_LABEL} color="info" size="small" />;
  if (attributes.agent_status === "active" && attributes.is_active === false)
    return <Chip label={AGENT_APP_OFF_LABEL} color="warning" size="small" variant="outlined" />;
  return (
    <Chip
      label={attributes.agent_status || "unknown"}
      color={STATUS_COLORS[attributes.agent_status] || "default"}
      size="small"
      variant="outlined"
    />
  );
};

const FilterSelect = ({ label, value, onChange, options, sx }) => (
  <TextField select size="small" label={label} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 160, ...sx }}>
    <MenuItem value="">Any</MenuItem>
    {options.map(([v, text]) => (
      <MenuItem key={v} value={v}>
        {text}
      </MenuItem>
    ))}
  </TextField>
);

const AgentIdentities = () => {
  const navigate = useNavigate();
  const isEnterprise = useIsEnterprise();
  const { workspaceId, setWorkspaceId, params: workspaceParams } = useWorkspaceFilter();
  const { queryParams, sortParam, updatePaginationData, searchTerm, tableProps, handlePageChange } = useListQuery({
    initialSort: { field: "name", direction: "asc" },
    initialPageSize: 25,
  });
  const [filters, setFilters] = useState({ agent_status: "", agent_type: "", min_assurance: "", user_id: "", project_id: "" });
  const [groupBy, setGroupBy] = useState(GROUP_BY.AGENT_TYPE);
  const [agents, setAgents] = useState([]);
  const [users, setUsers] = useState({});
  const [projects, setProjects] = useState({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  // Spend and last seen of the agents on this page, from one call per page.
  const [activity, setActivity] = useState({ byId: {}, lastSeenShown: false });
  const { can } = usePermissions();
  const canAnalytics = can(P.ANALYTICS_READ);

  const setFilter = (name) => (value) => {
    setFilters((f) => ({ ...f, [name]: value }));
    handlePageChange(1);
  };

  const fetchAgents = useCallback(async () => {
    setLoading(true);
    try {
      const params = { ...queryParams, ...workspaceParams };
      const sort = listSort(groupBy, sortParam);
      if (sort) params.sort = sort;
      else delete params.sort;
      Object.entries(filters).forEach(([k, v]) => {
        if (v !== "") params[k] = v.trim ? v.trim() : v;
      });
      const page = await listAgentApps(params);
      setAgents(page.data);
      updatePaginationData(page.totalCount, page.totalPages);
      setError("");
    } catch (e) {
      setError(e?.response?.data?.errors?.[0]?.detail || "Failed to load agents");
    } finally {
      setLoading(false);
    }
  }, [queryParams, workspaceParams, groupBy, sortParam, filters, updatePaginationData]);

  useEffect(() => {
    fetchAgents();
  }, [fetchAgents]);

  // Names for the owner and project columns and filters.
  useEffect(() => {
    apiClient
      .get("/users", { params: { all: true } })
      .then((r) => setUsers(Object.fromEntries((r.data?.data || []).map((u) => [String(u.id), u.attributes?.name || u.attributes?.email]))))
      .catch(() => setUsers({}));
    if (isEnterprise) {
      listProjects({ page_size: 500 })
        .then((r) => setProjects(Object.fromEntries(r.data.map((p) => [String(p.id), p.attributes?.name]))))
        .catch(() => setProjects({}));
    }
  }, [isEnterprise]);

  useEffect(() => {
    setActivity({ byId: {}, lastSeenShown: false });
    if (!canAnalytics || agents.length === 0) return;
    let live = true;
    getAppActivity(agents.map((a) => a.id))
      .then((r) => live && setActivity(r))
      .catch(() => live && setActivity({ byId: {}, lastSeenShown: false }));
    return () => {
      live = false;
    };
  }, [agents, canAnalytics]);

  const activityOf = (a) => activity.byId[String(a.id)];

  const starts = useMemo(() => groupStarts(agents, groupBy), [agents, groupBy]);

  const columns = [
    ...(groupBy
      ? [
          {
            field: "group",
            headerName: groupBy === GROUP_BY.PROJECT ? "Project" : "Agent type",
            renderCell: (a) =>
              starts.has(a.id) ? (
                <Typography variant="bodyLargeBold" data-testid={`group-${a.id}`}>
                  {groupLabel(a, groupBy, projects)}
                </Typography>
              ) : null,
          },
        ]
      : []),
    {
      field: "name",
      headerName: "Name",
      sortable: !groupBy,
      // As in the Apps list: a client that awaits approval is named in full.
      renderCell: (a) => (
        <>
          {a.attributes.name}
          {a.attributes.token_client?.approval_status === "pending" && <TokenClientIdentity client={a.attributes.token_client} />}
        </>
      ),
    },
    { field: "agent_type", headerName: "Agent type", sortable: !groupBy, renderCell: (a) => a.attributes.agent_type || "-" },
    { field: "user_id", headerName: "Owner", sortable: !groupBy, renderCell: (a) => users[String(a.attributes.user_id)] || `User ${a.attributes.user_id}` },
    ...(isEnterprise
      ? [
          {
            field: "project_id",
            headerName: "Project",
            sortable: !groupBy,
            renderCell: (a) => (a.attributes.project_id ? projects[String(a.attributes.project_id)] || `Project ${a.attributes.project_id}` : "-"),
          },
        ]
      : []),
    { field: "agent_status", headerName: "Status", sortable: !groupBy, renderCell: (a) => <AgentStatusChip attributes={a.attributes} /> },
    // The Community Edition has no minimum assurance, and no budgets: it
    // tracks no spend against them.
    ...(isEnterprise
      ? [
          { field: "min_assurance", headerName: "Min assurance", sortable: !groupBy, renderCell: (a) => a.attributes.min_assurance || "None" },
          {
            field: "monthly_budget",
            headerName: "Allocation",
            sortable: !groupBy,
            renderCell: (a) => (
              <span data-testid={`agent-allocation-${a.id}`}>{money(a.attributes.monthly_budget, activityOf(a)?.currency)}</span>
            ),
          },
        ]
      : []),
    ...(isEnterprise && canAnalytics
      ? [
          {
            field: "spend",
            headerName: "Spend this period",
            sortable: false,
            renderCell: (a) => {
              const u = activityOf(a);
              return (
                <span data-testid={`agent-spend-${a.id}`}>{u ? `${spendAmount(u)}${spendPercent(u)}` : "-"}</span>
              );
            },
          },
        ]
      : []),
    ...(canAnalytics && activity.lastSeenShown
      ? [
          {
            field: "last_seen",
            headerName: <LastSeenHeading />,
            sortable: false,
            renderCell: (a) => (
              <span data-testid={`agent-last-seen-${a.id}`}>
                {lastSeenText(activityOf(a) ? activityOf(a).last_seen : undefined, LAST_SEEN_DAYS)}
              </span>
            ),
          },
        ]
      : []),
  ];

  const anyFilter = Object.values(filters).some((v) => v !== "");
  const groupOptions = [
    [GROUP_BY.AGENT_TYPE, "Agent type"],
    ...(isEnterprise ? [[GROUP_BY.PROJECT, "Project"]] : []),
  ];

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Agent identities</Typography>
        <Can permission={P.APPS_WRITE} anywhere>
          <PrimaryButton variant="contained" startIcon={<AddIcon />} onClick={() => navigate("/admin/agent-identities/new")}>
            Add agent
          </PrimaryButton>
        </Can>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          Agents are Apps of kind agent: each has an owner, an agent type{isEnterprise && ", a minimum identity assurance"} and the identities
          (keys, tokens, workload IDs) that resolve to it. Suspend an agent to stop its calls at once.
        </Typography>
      </Box>
      <ContentBox>
        <WorkspaceFilter value={workspaceId} onChange={setWorkspaceId} sx={{ mb: 2 }} />
        <Box sx={{ display: "flex", flexWrap: "wrap", gap: 2, mb: 2 }}>
          <FilterSelect
            label="Status"
            value={filters.agent_status}
            onChange={setFilter("agent_status")}
            options={[...AGENT_STATUSES.map((s) => [s, s]), [AWAITING_APPROVAL, AWAITING_APPROVAL_LABEL]]}
          />
          <TextField
            size="small"
            label="Agent type"
            value={filters.agent_type}
            onChange={(e) => setFilter("agent_type")(e.target.value)}
          />
          {isEnterprise && (
            <FilterSelect
              label="Min assurance"
              value={filters.min_assurance}
              onChange={setFilter("min_assurance")}
              options={ASSURANCE_LEVELS.map((s) => [s, s])}
            />
          )}
          <FilterSelect
            label="Owner"
            value={filters.user_id}
            onChange={setFilter("user_id")}
            options={Object.entries(users).map(([id, name]) => [id, name])}
          />
          {isEnterprise && (
            <FilterSelect
              label="Project"
              value={filters.project_id}
              onChange={setFilter("project_id")}
              options={Object.entries(projects).map(([id, name]) => [id, name])}
            />
          )}
          <TextField
            select
            size="small"
            label="Group by"
            value={groupBy}
            onChange={(e) => {
              setGroupBy(e.target.value);
              handlePageChange(1);
            }}
            sx={{ minWidth: 160 }}
          >
            <MenuItem value={GROUP_BY.NONE}>No grouping</MenuItem>
            {groupOptions.map(([v, text]) => (
              <MenuItem key={v} value={v}>
                {text}
              </MenuItem>
            ))}
          </TextField>
        </Box>
        {error && (
          <Typography color="error" sx={{ mb: 2 }} role="alert">
            {error}
          </Typography>
        )}
        <DataTable
          {...tableProps}
          ariaLabel="Agent identities"
          searchPlaceholder="Search by name, description, or owner..."
          columns={columns}
          data={agents}
          loading={loading}
          onRowClick={(a) => navigate(`/admin/agent-identities/${a.id}`)}
          rowProps={(a) => ({
            "data-testid": `agent-row-${a.id}`,
            ...(groupBy && starts.has(a.id) && a.id !== agents[0]?.id
              ? { sx: { "& td": { borderTop: (theme) => `2px solid ${theme.palette.divider}` } } }
              : {}),
          })}
          emptyMessage={searchTerm || anyFilter ? "No agents match" : "No agents"}
          emptyState={
            !searchTerm && !anyFilter ? (
              <EmptyStateWidget
                title="No agents yet"
                description="Add an agent to give an automated client its own identity, budget and status."
              />
            ) : undefined
          }
        />
      </ContentBox>
    </>
  );
};

export default AgentIdentities;
