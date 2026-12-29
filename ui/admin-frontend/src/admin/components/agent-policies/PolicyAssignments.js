import React, { useState } from "react";
import { Alert, Box } from "@mui/material";
import ConfirmationDialog from "../common/ConfirmationDialog";
import DataTable from "../common/DataTable";
import { PrimaryButton } from "../../styles/sharedStyles";
import { FULL_ADMIN } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName, apiError } from "../coding-agents/format";
import AssignDialog from "./AssignDialog";
import { assignmentText, projectText, teamText } from "./assignmentText";
import { removalEffects } from "./policyCoverage";

/**
 * Where policy is assigned. Full administrators can assign it and remove an
 * assignment. onChanged gets a message after a change or an error.
 */
const PolicyAssignments = ({ policy, assignments, catalog, projects, teams, onChanged }) => {
  const canAssign = usePermissions().can(FULL_ADMIN);
  const [assigning, setAssigning] = useState(false);
  const [removing, setRemoving] = useState(null);
  const projectName = (id) => projectText(id, projects);
  const teamName = (id) => teamText(id, teams);

  // What applies afterwards depends on the assignments of all policies.
  const askRemove = async (assignment) => {
    try {
      const [all, policies] = await Promise.all([agentPolicyService.assignments(), agentPolicyService.list()]);
      const policyName = (id) => policies.find((p) => p.id === id)?.name || id;
      setRemoving({ assignment, effects: removalEffects(assignment, all, { catalog, projectName, teamName, policyName }) });
    } catch (err) {
      onChanged({ severity: "error", lines: [apiError(err, "Could not check what applies without the assignment.")] });
    }
  };

  const remove = async () => {
    const { assignment } = removing;
    setRemoving(null);
    try {
      await agentPolicyService.unassign(assignment);
      onChanged({ severity: "success", lines: [`Removed: ${assignmentText(assignment, catalog, projects, teams)}.`] });
    } catch (err) {
      onChanged({ severity: "error", lines: [apiError(err, "Could not remove the assignment.")] });
    }
  };

  const columns = [
    {
      field: "agent_type",
      headerName: "Agent type",
      renderCell: (a) => (a.agent_type ? agentTypeName(a.agent_type, catalog) : "All agent types"),
    },
    {
      field: "project_id",
      headerName: "Applies to",
      renderCell: (a) => {
        if (a.group_id) return `Team ${teamName(a.group_id)}, priority ${a.priority}`;
        return a.project_id ? `Project ${projectName(a.project_id)}` : "All projects (Studio-wide)";
      },
    },
  ];

  return (
    <>
      {canAssign && (
        <Box sx={{ display: "flex", justifyContent: "flex-end", mb: 2 }}>
          <PrimaryButton onClick={() => setAssigning(true)} disabled={!policy.current_version}>
            Assign
          </PrimaryButton>
        </Box>
      )}
      {canAssign && !policy.current_version && (
        <Alert severity="info" sx={{ mb: 2 }}>
          Publish a version before you assign the policy.
        </Alert>
      )}
      <DataTable
        ariaLabel="Assignments"
        columns={columns}
        data={assignments}
        rowKey="key"
        getRowLabel={(a) => assignmentText(a, catalog, projects, teams)}
        emptyMessage="Not assigned, so no agent gets it."
        actions={canAssign ? () => [{ key: "remove", label: "Remove", onClick: askRemove }] : undefined}
      />
      {assigning && (
        <AssignDialog
          policy={policy}
          catalog={catalog}
          onClose={() => setAssigning(false)}
          onAssigned={(a) => {
            setAssigning(false);
            onChanged({ severity: "success", lines: ["Assigned.", ...(a.note ? [a.note] : [])] });
          }}
        />
      )}
      <ConfirmationDialog
        open={Boolean(removing)}
        title={removing ? `Remove the assignment: ${assignmentText(removing.assignment, catalog, projects, teams)}` : ""}
        message={(removing?.effects || []).map((line) => (
          <Box component="span" key={line} sx={{ display: "block", mb: 1 }}>
            {line}
          </Box>
        ))}
        buttonLabel="Remove assignment"
        onConfirm={remove}
        onCancel={() => setRemoving(null)}
        iconName="hexagon-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
    </>
  );
};

export default PolicyAssignments;
