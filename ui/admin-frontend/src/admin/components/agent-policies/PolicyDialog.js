import React, { useState } from "react";
import { Alert, Button, Dialog, DialogActions, DialogContent, DialogTitle, Stack, TextField } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentPolicyService } from "../../services/agentPolicyService";
import { apiError } from "../coding-agents/format";

/**
 * Creates a policy without a version, or edits the name and description of
 * one. The API checks the values. onSaved gets the policy.
 */
const PolicyDialog = ({ policy, onClose, onSaved }) => {
  const isNew = !policy;
  const [form, setForm] = useState({ id: "", name: policy?.name || "", description: policy?.description || "" });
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
    const input = { name: form.name.trim(), description: form.description.trim() };
    let saved;
    try {
      saved = isNew
        ? await agentPolicyService.create({ id: form.id.trim(), ...input })
        : await agentPolicyService.update(policy.id, input);
    } catch (err) {
      setError(apiError(err, "Could not save the policy."));
      setSaving(false);
      return;
    }
    onSaved(saved);
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={save}>
        <DialogTitle>{isNew ? "Add policy" : `Edit ${policy.name}`}</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ pt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            {isNew && (
              <TextField
                {...field("id")}
                label="ID"
                required
                helperText="It cannot be changed later, and it is in the settings that the agents get."
              />
            )}
            <TextField {...field("name")} label="Name" required />
            <TextField {...field("description")} label="Description" multiline minRows={2} />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit" disabled={saving}>
            Save
          </PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

export default PolicyDialog;
