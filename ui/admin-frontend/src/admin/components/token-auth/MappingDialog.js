import React, { useMemo, useState } from "react";
import {
  Alert,
  Autocomplete,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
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
// permission is provisioned an App cloned from the template App. With a
// project (Enterprise), the App joins the project as a pending agent member.

const MappingDialog = ({ mapping, apps, projects = [], onClose, onSaved }) => {
  const initial = useMemo(
    () => ({
      permission_tag: mapping?.permission_tag || "",
      template_app_id: mapping?.template_app_id || null,
      description: mapping?.description || "",
      approval: approvalValue(mapping?.require_approval),
      project_id: mapping?.project_id || "",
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
      project_id: draft.project_id === "" ? null : Number(draft.project_id),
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
  // A mapping's project may since have been archived; keep it selectable so
  // the dialog does not silently clear it.
  const projectOptions = projects.map((p) => ({ id: Number(p.id), name: p.attributes?.name || `Project ${p.id}` }));
  if (draft.project_id !== "" && !projectOptions.some((p) => p.id === Number(draft.project_id))) {
    projectOptions.push({ id: Number(draft.project_id), name: `Project ${draft.project_id}` });
  }

  return (
    <Dialog open onClose={requestClose} maxWidth="sm" fullWidth aria-labelledby="mapping-dialog-title">
      <DialogTitle id="mapping-dialog-title">{mapping ? "Edit template mapping" : "Add template mapping"}</DialogTitle>
      <DialogContent>
        {apiError && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {apiError}
          </Alert>
        )}
        <DialogContentText variant="body2" sx={{ mb: 1 }}>
          A client with no App whose token carries this permission gets a new App copied from the template App. When a
          token matches several mappings, the App combines all of their templates.
        </DialogContentText>
        <Stack spacing={2} sx={{ mt: 1 }}>
          <TextField
            label="Permission"
            value={draft.permission_tag}
            onChange={(e) => set("permission_tag", e.target.value)}
            error={!!errors.permission_tag}
            helperText={errors.permission_tag || "A value of the token's permissions claim, e.g. billing.read. The issuer sets which claim that is (permissions, roles, scp or scope)."}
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
                helperText={errors.template_app_id || "Its LLMs, tools, data sources and budget are copied to the new App. Later changes to the template do not reach Apps already created from it."}
              />
            )}
          />
          <TextField
            label="Description"
            value={draft.description}
            onChange={(e) => set("description", e.target.value)}
            multiline
            minRows={2}
            helperText="For administrators only: what this mapping is for."
          />
          {projectOptions.length > 0 && (
            <TextField
              select
              label="Project"
              value={draft.project_id === "" ? "" : Number(draft.project_id)}
              onChange={(e) => set("project_id", e.target.value)}
              helperText="Optional. The new App joins this project as an agent member and waits for an approver in the project's workspace before its client can use it; its allocation is reserved in the project's budget while it waits. If a token matches mappings for two different projects, it is refused; mappings without a project go with the project of the others."
              inputProps={{ "data-testid": "mapping-project" }}
            >
              <MenuItem value="">No project</MenuItem>
              {projectOptions.map((p) => (
                <MenuItem key={p.id} value={p.id}>
                  {p.name}
                </MenuItem>
              ))}
            </TextField>
          )}
          <TextField
            select
            label="Approval"
            value={draft.approval}
            onChange={(e) => set("approval", e.target.value)}
            helperText="Whether an App created from this mapping waits for an approver before its client can use it. If any matching mapping requires approval, the App waits."
          >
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
