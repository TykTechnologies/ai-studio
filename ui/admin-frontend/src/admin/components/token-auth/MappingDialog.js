import React, { useMemo, useState } from "react";
import {
  Alert,
  Autocomplete,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  MenuItem,
  Stack,
  TextField,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { useUnsavedChangesGuard } from "../../../components/unsaved-changes";
import useGuardedClose from "./useGuardedClose";
import { APPROVAL_OPTIONS, apiErrorText, approvalApi, approvalValue } from "./tokenAuthApi";

// Add or edit a template mapping (TAS-51): a client whose token carries the
// permission is provisioned an App cloned from the template App.

const MappingDialog = ({ mapping, apps, onClose, onSaved }) => {
  const initial = useMemo(
    () => ({
      permission_tag: mapping?.permission_tag || "",
      template_app_id: mapping?.template_app_id || null,
      description: mapping?.description || "",
      approval: approvalValue(mapping?.require_approval),
    }),
    [mapping],
  );
  const [draft, setDraft] = useState(initial);
  const [errors, setErrors] = useState({});
  const [apiError, setApiError] = useState(null);
  const [busy, setBusy] = useState(false);
  const dirty = JSON.stringify(draft) !== JSON.stringify(initial);
  useUnsavedChangesGuard(dirty);
  const [requestClose, closePrompt] = useGuardedClose(dirty, onClose);
  const set = (field, value) => setDraft((d) => ({ ...d, [field]: value }));

  const save = async () => {
    const found = {};
    if (!draft.permission_tag.trim()) found.permission_tag = "A permission is required";
    if (!draft.template_app_id) found.template_app_id = "Choose the template App";
    setErrors(found);
    if (Object.keys(found).length) return;
    setBusy(true);
    setApiError(null);
    const body = {
      permission_tag: draft.permission_tag.trim(),
      template_app_id: draft.template_app_id,
      description: draft.description,
      require_approval: approvalApi(draft.approval),
    };
    try {
      if (mapping) await apiClient.put(`/token-auth/template-mappings/${mapping.id}`, body);
      else await apiClient.post("/token-auth/template-mappings", body);
      onSaved();
    } catch (err) {
      setApiError(apiErrorText(err, "Failed to save the mapping."));
      setBusy(false);
    }
  };

  const selectedApp = apps.find((a) => a.id === draft.template_app_id) || null;

  return (
    <Dialog open onClose={requestClose} maxWidth="sm" fullWidth aria-labelledby="mapping-dialog-title">
      <DialogTitle id="mapping-dialog-title">{mapping ? "Edit template mapping" : "Add template mapping"}</DialogTitle>
      <DialogContent>
        {apiError && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {apiError}
          </Alert>
        )}
        <Stack spacing={2} sx={{ mt: 1 }}>
          <TextField
            label="Permission"
            value={draft.permission_tag}
            onChange={(e) => set("permission_tag", e.target.value)}
            error={!!errors.permission_tag}
            helperText={errors.permission_tag || "A value of the token's permissions claim, e.g. billing.read."}
          />
          <Autocomplete
            options={apps}
            value={selectedApp}
            getOptionLabel={(a) => a.name}
            isOptionEqualToValue={(a, b) => a.id === b.id}
            onChange={(_, app) => set("template_app_id", app?.id || null)}
            renderInput={(params) => (
              <TextField
                {...params}
                label="Template App"
                error={!!errors.template_app_id}
                helperText={errors.template_app_id || "Its LLMs, tools, datasources and budget are copied to the new App."}
              />
            )}
          />
          <TextField label="Description" value={draft.description} onChange={(e) => set("description", e.target.value)} multiline minRows={2} />
          <TextField select label="Approval" value={draft.approval} onChange={(e) => set("approval", e.target.value)}>
            {APPROVAL_OPTIONS.map((o) => (
              <MenuItem key={o.value} value={o.value}>
                {o.value === "default" ? "Default (follow the auto-provisioning setting)" : o.label}
              </MenuItem>
            ))}
          </TextField>
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={requestClose} disabled={busy}>
          Cancel
        </Button>
        <Button variant="contained" onClick={save} disabled={busy}>
          Save
        </Button>
      </DialogActions>
      {closePrompt}
    </Dialog>
  );
};

export default MappingDialog;
