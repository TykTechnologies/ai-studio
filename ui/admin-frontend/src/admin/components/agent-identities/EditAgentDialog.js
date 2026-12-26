import React, { useState } from "react";
import { Alert, Dialog, DialogActions, DialogContent, DialogTitle } from "@mui/material";
import { PrimaryButton, SecondaryOutlineButton } from "../../styles/sharedStyles";
import { errorDetail, fieldErrorDetail, updateAgent } from "../../services/agentIdentityService";
import { ManagedEditBanner } from "../common/ExternallyManaged";
import { isMemberApp } from "../apps/AppProject";
import AgentFields from "./AgentFields";
import SubjectAssertionFields from "./SubjectAssertionFields";

/**
 * Edits an agent's type and minimum assurance (a project's member agent has
 * them from its project) and, for a full administrator, which users it may
 * name as the one it acts for. Only what changed is sent
 * (PATCH keeps the rest), and a refusal (402 in the Community Edition, 409
 * naming the Microgateways that cannot enforce the assurance) stays in the
 * dialog. Mount it only while open.
 */
const EditAgentDialog = ({ app, isEnterprise, isFullAdmin = false, onClose, onSaved }) => {
  const stored = {
    agent_type: app.attributes.agent_type || "",
    min_assurance: app.attributes.min_assurance || "",
    may_assert_subject: app.attributes.may_assert_subject === true,
    assert_subject_pattern: app.attributes.assert_subject_pattern || "",
  };
  const [values, setValues] = useState(stored);
  const [error, setError] = useState("");
  const [patternError, setPatternError] = useState("");
  const [saving, setSaving] = useState(false);

  const next = { ...values, agent_type: values.agent_type.trim(), assert_subject_pattern: values.assert_subject_pattern.trim() };
  const changes = Object.fromEntries(Object.entries(next).filter(([k, v]) => v !== stored[k]));

  const save = async () => {
    setSaving(true);
    setError("");
    setPatternError("");
    try {
      onSaved(await updateAgent(app.id, changes));
    } catch (e) {
      // Without the field (a full administrator's), the banner has the error.
      const field = isFullAdmin ? fieldErrorDetail(e, "assert_subject_pattern") : "";
      if (field) setPatternError(field);
      else setError(errorDetail(e, "Failed to save the agent"));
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
        {!isMemberApp(app.attributes) && (
          <AgentFields
            agentType={values.agent_type}
            minAssurance={values.min_assurance}
            storedAssurance={stored.min_assurance}
            onChange={(change) => setValues((v) => ({ ...v, ...change }))}
            isEnterprise={isEnterprise}
            disabled={saving}
            sx={{ mt: 1, mb: 1 }}
          />
        )}
        {isFullAdmin && (
          <SubjectAssertionFields
            mayAssert={values.may_assert_subject}
            pattern={values.assert_subject_pattern}
            error={patternError}
            onChange={(change) => {
              setPatternError("");
              setValues((v) => ({ ...v, ...change }));
            }}
            disabled={saving}
          />
        )}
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
