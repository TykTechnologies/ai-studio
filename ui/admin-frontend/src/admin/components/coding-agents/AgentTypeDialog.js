import React, { useState } from "react";
import { Alert, Button, Dialog, DialogActions, DialogContent, DialogTitle, Stack, TextField } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import SessionCaps, { useSessionCaps } from "../common/SessionCaps";
import { agentTypeService } from "../../services/agentTypeService";
import { apiError } from "./format";

const versions = (text) => text.split(/[\s,]+/).filter(Boolean);

/**
 * Creates or edits an agent type. A built-in one keeps its name, and has no
 * pattern when the gateway recognises it itself (detection_fixed). Saving a
 * discovered one makes it custom. Values are checked by the API.
 */
const AgentTypeDialog = ({ agentType, onClose, onSaved }) => {
  const isNew = !agentType.id;
  const builtin = agentType.status === "builtin";
  const hasPattern = !agentType.detection_fixed;
  const [form, setForm] = useState({
    id: agentType.id || "",
    name: agentType.name || "",
    pattern: agentType.detection?.user_agent_pattern || "",
    min: agentType.min_version || "",
    blocked: (agentType.blocked_versions || []).join(", "),
  });
  const caps = useSessionCaps(isNew ? "" : `/agent-types/${encodeURIComponent(agentType.id)}`);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const field = (name) => ({
    value: form[name],
    onChange: (e) => setForm({ ...form, [name]: e.target.value }),
    size: "small",
    fullWidth: true,
  });

  const save = async (e) => {
    e.preventDefault();
    setSaving(true);
    setError("");
    const input = { min_version: form.min.trim(), blocked_versions: versions(form.blocked) };
    if (!builtin) input.name = form.name.trim();
    if (hasPattern) input.detection = { user_agent_pattern: form.pattern.trim() };
    try {
      if (isNew) await agentTypeService.create({ id: form.id.trim(), ...input });
      else await agentTypeService.update(agentType.id, input);
    } catch (err) {
      setError(apiError(err, "Could not save the agent type."));
      setSaving(false);
      return;
    }
    const capsError = await caps.save();
    if (capsError) {
      setError(`The session spend cap was not saved: ${capsError}`);
      setSaving(false);
      return;
    }
    onSaved();
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={save}>
        <DialogTitle>{isNew ? "Add agent type" : `Edit ${agentType.name}`}</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ pt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            {agentType.status === "discovered" && <Alert severity="info">Saving makes this a custom agent type.</Alert>}
            {isNew && (
              <TextField
                {...field("id")}
                label="ID"
                required
                helperText="Lowercase letters, digits and _. It cannot be changed later. A client that declares acme-bot belongs to acme_bot."
              />
            )}
            {!builtin && <TextField {...field("name")} label="Name" required />}
            {hasPattern && (
              <TextField
                {...field("pattern")}
                label="User-Agent product"
                helperText="The product name at the start of the User-Agent, such as acme-bot, or its beginning followed by *. Used by hub-managed Microgateways."
              />
            )}
            <TextField {...field("min")} label="Minimum version" helperText="Calls of an older version are flagged. Empty for any." />
            <TextField {...field("blocked")} label="Blocked versions" helperText="Exact versions, separated by commas. Their calls are flagged, not stopped." />
            <SessionCaps caps={caps} />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit" disabled={saving || caps.invalid}>
            Save
          </PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

export default AgentTypeDialog;
