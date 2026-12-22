import React, { useState } from "react";
import { Alert, Dialog, DialogActions, DialogContent, DialogTitle } from "@mui/material";
import { PrimaryButton, SecondaryOutlineButton } from "../../styles/sharedStyles";
import { errorDetail, updateAgent } from "../../services/agentIdentityService";
import { ManagedEditBanner } from "../common/ExternallyManaged";
import AgentFields from "./AgentFields";

/**
 * Edits an agent's type and minimum assurance. Only what changed is sent
 * (PATCH keeps the rest), and a refusal (402 in the Community Edition, 409
 * naming the Microgateways that cannot enforce the assurance) stays in the
 * dialog. Mount it only while open.
 */
const EditAgentDialog = ({ app, isEnterprise, onClose, onSaved }) => {
  const stored = {
    agent_type: app.attributes.agent_type || "",
    min_assurance: app.attributes.min_assurance || "",
  };
  const [values, setValues] = useState(stored);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);

  const next = { ...values, agent_type: values.agent_type.trim() };
  const changes = Object.fromEntries(Object.entries(next).filter(([k, v]) => v !== stored[k]));

  const save = async () => {
    setSaving(true);
    setError("");
    try {
      onSaved(await updateAgent(app.id, changes));
    } catch (e) {
      setError(errorDetail(e, "Failed to save the agent"));
      setSaving(false);
    }
  };

  return (
    <Dialog open onClose={saving ? undefined : onClose} maxWidth="sm" fullWidth data-testid="agent-edit-dialog">
      <DialogTitle>Edit agent</DialogTitle>
      <DialogContent>
        <ManagedEditBanner managedBy={app.attributes.managed_by} />
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        <AgentFields
          agentType={values.agent_type}
          minAssurance={values.min_assurance}
          storedAssurance={stored.min_assurance}
          onChange={(change) => setValues((v) => ({ ...v, ...change }))}
          isEnterprise={isEnterprise}
          disabled={saving}
          sx={{ mt: 1, mb: 1 }}
        />
      </DialogContent>
      <DialogActions>
        <SecondaryOutlineButton onClick={onClose} disabled={saving}>
          Cancel
        </SecondaryOutlineButton>
        <PrimaryButton variant="contained" onClick={save} disabled={saving || Object.keys(changes).length === 0}>
          Save
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

export default EditAgentDialog;
