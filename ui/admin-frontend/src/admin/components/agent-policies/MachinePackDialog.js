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
} from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName, apiError } from "../coding-agents/format";
import { isMachineOnly } from "./machineOnly";
import { useLoaded, useProjects } from "./useAgentPolicies";
import usePolicyConfirmation from "./usePolicyConfirmation";

const PLATFORMS = { macos: "macOS", windows: "Windows", linux: "Linux" };
const DELIVERIES = {
  served: "From AI Studio after sign-in; the machine gets the rest",
  machine: "All on the machine",
};

const save = ({ blob, name }) => {
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  document.body.appendChild(link);
  link.click();
  link.remove();
  URL.revokeObjectURL(url);
};

/** Downloads the files that put a version of policy on managed machines. */
const MachinePackDialog = ({ policy, version, catalog, onClose }) => {
  const [form, setForm] = useState({ agent_type: "", platform: "", delivery: "served", project_id: 0 });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const projects = useProjects(true);
  const confirmation = usePolicyConfirmation();
  const load = useCallback(() => agentPolicyService.agentTypes(policy.id, version), [policy.id, version]);
  const { data: agentTypes, error: loadError } = useLoaded(load);
  const field = (name) => ({
    select: true,
    id: `machine-pack-${name}`,
    value: form[name],
    onChange: (e) => setForm({ ...form, [name]: e.target.value }),
  });
  const machineOnly = isMachineOnly(form.agent_type);
  const delivery = machineOnly ? "machine" : form.delivery;
  const items = (labels) =>
    Object.entries(labels).map(([value, label]) => (
      <MenuItem key={value} value={value}>
        {label}
      </MenuItem>
    ));

  const download = async () => {
    setBusy(true);
    setError("");
    try {
      const file = await confirmation.run((confirmed) =>
        agentPolicyService.machinePack(policy.id, version, {
          ...form,
          delivery,
          project_id: form.project_id || null,
          confirmed_agent_types: confirmed,
        }),
      );
      if (file) {
        save(file);
        onClose();
        return;
      }
    } catch (err) {
      setError(apiError(err, "Could not download the files."));
    }
    setBusy(false);
  };

  return (
    <>
      <Dialog open onClose={onClose} fullWidth maxWidth="sm">
        <DialogTitle>
          Files for managed machines: {policy.name}, version {version}
        </DialogTitle>
        <DialogContent>
          {loadError && <Alert severity="error">{apiError(loadError, "Could not load the agent types.")}</Alert>}
          {!agentTypes && !loadError && <CircularProgress />}
          {agentTypes && (
            <Stack spacing={2} sx={{ pt: 1 }}>
              {error && <Alert severity="error">{error}</Alert>}
              <TextField {...field("agent_type")} label="Agent type">
                {items(Object.fromEntries(agentTypes.map((t) => [t, agentTypeName(t, catalog)])))}
              </TextField>
              <TextField {...field("platform")} label="Platform">
                {items(PLATFORMS)}
              </TextField>
              <TextField
                {...field("delivery")}
                value={delivery}
                disabled={machineOnly}
                label="Settings"
                helperText={machineOnly ? `AI Studio does not send ${agentTypeName(form.agent_type, catalog)} its settings.` : undefined}
              >
                {items(DELIVERIES)}
              </TextField>
              {projects.length > 0 && (
                <TextField {...field("project_id")} label="Project" helperText="The project that the settings are for.">
                  <MenuItem value={0}>None</MenuItem>
                  {projects.map((p) => (
                    <MenuItem key={p.id} value={p.id}>
                      {p.name}
                    </MenuItem>
                  ))}
                </TextField>
              )}
            </Stack>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton onClick={download} disabled={busy || !agentTypes || !form.agent_type || !form.platform}>
            Download
          </PrimaryButton>
        </DialogActions>
      </Dialog>
      {confirmation.dialog}
    </>
  );
};

export default MachinePackDialog;
