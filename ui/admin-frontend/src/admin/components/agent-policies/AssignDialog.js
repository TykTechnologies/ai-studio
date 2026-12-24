import React, { useCallback, useState } from "react";
import {
  Alert,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  MenuItem,
  Stack,
  TextField,
  Typography,
} from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName, apiError } from "../coding-agents/format";
import { fetchProjects, useLoaded } from "./useAgentPolicies";
import usePolicyConfirmation from "./usePolicyConfirmation";

const ALL = "all";

/** Assigns the current version of policy. onAssigned gets the assignment. */
const AssignDialog = ({ policy, catalog, onClose, onAssigned }) => {
  const [agentType, setAgentType] = useState("");
  const [projectId, setProjectId] = useState(0);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const confirmation = usePolicyConfirmation();
  const load = useCallback(async () => {
    const [agentTypes, assignments, policies, projects] = await Promise.all([
      agentPolicyService.agentTypes(policy.id, policy.current_version),
      agentPolicyService.assignments(),
      agentPolicyService.list(),
      // Without them the dialog could not show what "Studio-wide" leaves out.
      fetchProjects(),
    ]);
    return { agentTypes, assignments, policies, projects };
  }, [policy.id, policy.current_version]);
  const { data, error: loadError } = useLoaded(load);

  const target = { agent_type: agentType === ALL ? "" : agentType, project_id: projectId || null };
  const complete = agentType !== "" && (agentType !== ALL || projectId !== 0);
  const replaced =
    complete &&
    data?.assignments.find((a) => a.agent_type === target.agent_type && (a.project_id || null) === target.project_id);

  const save = async () => {
    setSaving(true);
    setError("");
    let assigned;
    try {
      assigned = await confirmation.run(async (confirmed) => {
        // An assignment takes the version that is current then.
        const now = await agentPolicyService.get(policy.id);
        if (now.current_version !== policy.current_version) {
          throw new Error(`Version ${now.current_version} is the current version now. Reload the page to look at it first.`);
        }
        return agentPolicyService.assign({ ...target, pack_id: policy.id, confirmed_agent_types: confirmed });
      });
    } catch (err) {
      setError(err.response ? apiError(err, "Could not assign the policy.") : err.message);
    }
    setSaving(false);
    if (assigned) onAssigned(assigned);
  };

  return (
    <>
      <Dialog open onClose={onClose} fullWidth maxWidth="sm">
        <DialogTitle>Assign {policy.name}</DialogTitle>
        <DialogContent>
          {loadError && <Alert severity="error">{apiError(loadError, "Could not load where the policy can be assigned.")}</Alert>}
          {!data && !loadError && <CircularProgress />}
          {data && (
            <Stack spacing={2} sx={{ pt: 1 }}>
              {error && <Alert severity="error">{error}</Alert>}
              <TextField
                select
                id="assign-agent-type"
                label="Agent type"
                value={agentType}
                onChange={(e) => setAgentType(e.target.value)}
              >
                {data.projects.length > 0 && <MenuItem value={ALL}>All agent types of a project</MenuItem>}
                {data.agentTypes.map((t) => (
                  <MenuItem key={t} value={t}>
                    {agentTypeName(t, catalog)}
                  </MenuItem>
                ))}
              </TextField>
              <TextField
                select
                id="assign-project"
                label="Project"
                value={projectId}
                onChange={(e) => setProjectId(Number(e.target.value))}
                helperText="A policy for the agent type in a project comes first, then the project's policy for all agent types, then the agent type's Studio-wide one."
              >
                <MenuItem value={0}>{agentType === ALL ? "Choose a project" : "All projects (Studio-wide)"}</MenuItem>
                {data.projects.map((p) => (
                  <MenuItem key={p.id} value={p.id}>
                    {p.name}
                  </MenuItem>
                ))}
              </TextField>
              {replaced && (
                <Alert severity="info">
                  {replaced.pack_id === policy.id
                    ? "The policy is already assigned there."
                    : `This replaces "${data.policies.find((p) => p.id === replaced.pack_id)?.name || replaced.pack_id}", which is assigned there now.`}
                </Alert>
              )}
              <Typography variant="body2" color="text.secondary">
                The assignment follows the policy: agents get each new version once it is published.
              </Typography>
            </Stack>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton onClick={save} disabled={saving || !data || !complete}>
            Assign
          </PrimaryButton>
        </DialogActions>
      </Dialog>
      {confirmation.dialog}
    </>
  );
};

export default AssignDialog;
