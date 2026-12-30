import React, { useCallback, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Alert, Button, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import PolicyDialog from "../components/agent-policies/PolicyDialog";
import { assignmentText } from "../components/agent-policies/assignmentText";
import { useAssignedProjects, useAssignedTeams, useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { apiError, formatTime } from "../components/coding-agents/format";
import { agentPolicyService } from "../services/agentPolicyService";
import { ContentBox, PrimaryButton, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";

const NONE = [];

// The managed policies of coding agents (TAS-100), in both editions.
const AgentPolicies = () => {
  const { can } = usePermissions();
  const navigate = useNavigate();
  const catalog = useAgentTypeCatalog();
  const [adding, setAdding] = useState(false);
  const fetchAll = useCallback(async () => {
    const [policies, assignments] = await Promise.all([agentPolicyService.list(), agentPolicyService.assignments()]);
    return { policies, assignments };
  }, []);
  const { data, error, reload } = useLoaded(fetchAll);
  const projects = useAssignedProjects(data?.assignments || NONE);
  const teams = useAssignedTeams(data?.assignments || NONE);
  const open = (p) => navigate(`/admin/agent-policies/${encodeURIComponent(p.id)}`);

  const columns = [
    {
      field: "name",
      headerName: "Policy",
      renderCell: (p) => (
        <>
          {p.name}
          <Typography variant="caption" color="text.secondary" component="div" sx={{ wordBreak: "break-all" }}>
            {p.id}
          </Typography>
        </>
      ),
    },
    { field: "current_version", headerName: "Current version", renderCell: (p) => p.current_version || "Not published" },
    {
      field: "assigned",
      headerName: "Assigned to",
      renderCell: (p) => {
        const assigned = data.assignments.filter((a) => a.pack_id === p.id);
        if (assigned.length === 0) return "Nothing";
        return assigned.map((a) => <div key={a.key}>{assignmentText(a, catalog, projects, teams)}</div>);
      },
    },
    { field: "updated_at", headerName: "Changed", renderCell: (p) => formatTime(p.updated_at) },
  ];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Agent policies
        </Typography>
        {can(P.POLICY_PACKS_WRITE) && <PrimaryButton onClick={() => setAdding(true)}>Add policy</PrimaryButton>}
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          What coding agents may do. A policy is written once, and each agent gets it as its own settings. A new version
          applies wherever the policy is assigned.
        </Typography>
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
            {apiError(error, "Could not load the policies.")}
          </Alert>
        )}
        {(data || !error) && (
          <DataTable
            ariaLabel="Agent policies"
            columns={columns}
            data={data?.policies || NONE}
            loading={!data}
            emptyMessage="No policies"
            onRowClick={open}
          />
        )}
      </ContentBox>
      {adding && <PolicyDialog onClose={() => setAdding(false)} onSaved={open} />}
    </>
  );
};

export default AgentPolicies;
