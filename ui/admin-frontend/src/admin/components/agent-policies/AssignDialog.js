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
import { useEdition } from "../../context/EditionContext";
import { teamText } from "./assignmentText";
import { MACHINE_ONLY, PORTAL_SETUP, isMachineOnly } from "./machineOnly";
import { fetchProjects, fetchTeams, useLoaded } from "./useAgentPolicies";
import usePolicyConfirmation from "./usePolicyConfirmation";

const ALL = "all";

const FOLLOWS = "The assignment follows the policy: agents get each new version once it is published.";

const join = (names) => [names.slice(0, -1).join(", "), names[names.length - 1]].filter(Boolean).join(" and ");

const howItArrives = (agentType, catalog, isEnterprise) => {
  const all = agentType === ALL;
  if (!all && !isMachineOnly(agentType)) return FOLLOWS;
  const types = all ? MACHINE_ONLY : [agentType];
  const names = (list) => join(list.map((t) => agentTypeName(t, catalog)));
  let text = `AI Studio does not send ${names(types)} ${all ? "their" : "its"} settings.`;
  if (isEnterprise) {
    text += " Install the files for managed machines, and again for each new version.";
  } else {
    const setup = types.filter((t) => PORTAL_SETUP.includes(t));
    const none = types.filter((t) => !PORTAL_SETUP.includes(t));
    if (setup.length > 0) text += ` Users of ${names(setup)} copy them from the setup in the Portal, and again for each new version.`;
    if (none.length > 0) text += ` The Portal has no setup for ${names(none)}.`;
    text += " Files for managed machines need the Enterprise Edition.";
  }
  return all ? `${FOLLOWS} ${text}` : text;
};

/** Assigns the current version of policy. onAssigned gets the assignment. */
const AssignDialog = ({ policy, catalog, onClose, onAssigned }) => {
  const [agentType, setAgentType] = useState("");
  const [projectId, setProjectId] = useState(0);
  const [teamId, setTeamId] = useState(0);
  const [priority, setPriority] = useState("");
  const { isEnterprise } = useEdition();
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const confirmation = usePolicyConfirmation();
  const load = useCallback(async () => {
    const [agentTypes, assignments, policies, projects, teams] = await Promise.all([
      agentPolicyService.agentTypes(policy.id, policy.current_version),
      agentPolicyService.assignments(),
      agentPolicyService.list(),
      // Without them the dialog could not show what "Studio-wide" leaves out.
      fetchProjects(),
      isEnterprise ? fetchTeams() : [],
    ]);
    return { agentTypes, assignments, policies, projects, teams };
  }, [policy.id, policy.current_version, isEnterprise]);
  const { data, error: loadError } = useLoaded(load);

  const target = teamId
    ? { agent_type: agentType, group_id: teamId }
    : { agent_type: agentType === ALL ? "" : agentType, project_id: projectId || null };
  const complete = agentType !== "" && (agentType !== ALL || projectId !== 0);
  const replaced =
    complete &&
    data?.assignments.find((a) =>
        a.agent_type === target.agent_type &&
        (a.project_id || 0) === projectId &&
        (a.group_id || 0) === teamId,
    );
  const ranked = teamId && agentType ? data.assignments.filter((a) => a.group_id && a.agent_type === agentType) : [];

  const order = teamId && priority !== "" ? { priority: Number(priority) } : {};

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
        return agentPolicyService.assign({ ...target, ...order, pack_id: policy.id, confirmed_agent_types: confirmed });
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
                {data.projects.length > 0 && !teamId && <MenuItem value={ALL}>All agent types of a project</MenuItem>}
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
                helperText="A policy for the agent type in a project comes first, then the project's policy for all agent types, then the one of the user's team, then the agent type's Studio-wide one."
                disabled={teamId !== 0}
              >
                <MenuItem value={0}>{agentType === ALL ? "Choose a project" : "All projects (Studio-wide)"}</MenuItem>
                {data.projects.map((p) => (
                  <MenuItem key={p.id} value={p.id}>
                    {p.name}
                  </MenuItem>
                ))}
              </TextField>
              {data.teams.length > 0 && agentType !== ALL && (
                <TextField
                  select
                  id="assign-team"
                  label="Team"
                  value={teamId}
                  onChange={(e) => setTeamId(Number(e.target.value))}
                  disabled={projectId !== 0}
                  helperText="For the members of one team, in all projects that have no policy of their own."
                >
                  <MenuItem value={0}>Everyone</MenuItem>
                  {data.teams.map((g) => (
                    <MenuItem key={g.id} value={g.id}>
                      {g.name}
                    </MenuItem>
                  ))}
                </TextField>
              )}
              {teamId !== 0 && (
                <TextField
                  type="number"
                  id="assign-priority"
                  label="Priority"
                  value={priority}
                  onChange={(e) => setPriority(e.target.value)}
                  inputProps={{ min: 1, max: 10000 }}
                  helperText={
                    <>
                      For someone in several teams, the policy with the lowest number applies. Each team needs
                      a number of its own. Leave it empty to {replaced ? "keep it" : "put the team last"}.
                      {ranked.length > 0 &&
                        ` Now: ${ranked.map((a) => `${a.priority} ${teamText(a.group_id, data.teams)}`).join(", ")}.`}
                    </>
                  }
                />
              )}
              {replaced && (
                <Alert severity="info">
                  {replaced.pack_id === policy.id
                    ? "The policy is already assigned there."
                    : `This replaces "${data.policies.find((p) => p.id === replaced.pack_id)?.name || replaced.pack_id}", which is assigned there now.`}
                </Alert>
              )}
              <Typography variant="body2" color="text.secondary">
                {howItArrives(agentType, catalog, isEnterprise)}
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
