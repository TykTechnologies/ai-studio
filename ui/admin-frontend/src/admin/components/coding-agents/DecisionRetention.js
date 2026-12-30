import React, { useState } from "react";
import { Alert, Button, CircularProgress, Dialog, DialogActions, DialogContent, DialogTitle, Link, Stack, TextField, Typography } from "@mui/material";
import { usePermissions } from "../../context/PermissionsContext";
import { FULL_ADMIN } from "../../rbac/permissions";
import { toolDecisionService } from "../../services/toolDecisionService";
import { DangerButton, PrimaryButton } from "../../styles/sharedStyles";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { apiError } from "./format";

const DAY = 24 * 3600e3;
const days = (n) => `${n} ${n === 1 ? "day" : "days"}`;

/** How many days of the stored decisions a retention of n days removes, by the server's clock. */
export const removedDays = ({ oldest_decision_at: oldest, now }, n) =>
  oldest ? Math.max(0, Math.ceil((Date.parse(now) - Date.parse(oldest)) / DAY - n)) : 0;

const RetentionDialog = ({ onClose, onSaved }) => {
  // Read again: what is stored changes while the page is open.
  const { data: stored, error: loadError } = useLoaded(toolDecisionService.settings);
  const [typed, setTyped] = useState(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  const value = typed ?? String(stored?.retention_days ?? "");
  const wanted = Number(value);
  const valid = !!stored && Number.isInteger(wanted) && wanted >= 1 && wanted <= stored.max_retention_days;
  const shorter = valid && wanted < stored.retention_days;
  const removed = shorter ? removedDays(stored, wanted) : 0;
  const SaveButton = shorter ? DangerButton : PrimaryButton;

  const save = async () => {
    setSaving(true);
    setError("");
    try {
      onSaved(await toolDecisionService.saveSettings({ retention_days: wanted }));
    } catch (err) {
      setError(apiError(err, "Could not save the retention."));
      setSaving(false);
    }
  };

  return (
    <Dialog open onClose={saving ? undefined : onClose} fullWidth maxWidth="sm" aria-labelledby="decision-retention-title">
      <DialogTitle id="decision-retention-title">How long decisions are kept</DialogTitle>
      <DialogContent>
        {loadError && <Alert severity="error">{apiError(loadError, "Could not load the retention.")}</Alert>}
        {!stored && !loadError && <CircularProgress />}
        {stored && (
          <Stack spacing={2} sx={{ pt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            <TextField
              type="number"
              label="Retention (days)"
              value={value}
              disabled={saving}
              onChange={(e) => setTyped(e.target.value)}
              error={!valid}
              helperText={`${valid ? "A" : "Enter a"} whole number from 1 to ${stored.max_retention_days}. The default is ${stored.default_retention_days}.`}
              inputProps={{ min: 1, max: stored.max_retention_days }}
            />
            {shorter && (
              <Alert severity="warning">
                {removed > 0
                  ? `This deletes ${days(removed)} of decisions: those older than ${days(wanted)}. They cannot be restored. It can take up to about a day longer until they are gone.`
                  : `No stored decision is older than ${days(wanted)}, so nothing is deleted now.`}
              </Alert>
            )}
          </Stack>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <SaveButton onClick={save} disabled={saving || !valid || wanted === stored.retention_days}>
          {removed > 0 ? "Shorten and delete" : "Save"}
        </SaveButton>
      </DialogActions>
    </Dialog>
  );
};

/** Says how long tool decisions are kept; full administrators can change it. */
const DecisionRetention = ({ retentionDays, onSaved }) => {
  const { can } = usePermissions();
  const [open, setOpen] = useState(false);
  return (
    <Typography variant="body2" color="text.secondary" component="div" sx={{ mb: 2 }}>
      {retentionDays ? `Decisions are kept for ${days(retentionDays)}.` : ""}
      {can(FULL_ADMIN) && (
        <Link component="button" type="button" variant="body2" onClick={() => setOpen(true)} sx={{ ml: retentionDays ? 1 : 0 }}>
          Change how long decisions are kept
        </Link>
      )}
      {open && (
        <RetentionDialog
          onClose={() => setOpen(false)}
          onSaved={(settings) => {
            setOpen(false);
            onSaved(settings);
          }}
        />
      )}
    </Typography>
  );
};

export default DecisionRetention;
