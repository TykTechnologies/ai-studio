import React, { useEffect, useState } from "react";
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  TextField,
  Typography,
} from "@mui/material";

// The reason dialog of an anomaly action. action is acknowledge, resolve or
// expected; onConfirm(reason) returns a promise and rejects with the API
// error, shown in the dialog (a 409 means the status no longer allows it).

export const ACTIONS = {
  acknowledge: {
    title: "Acknowledge this anomaly",
    button: "Acknowledge",
    help: "Owners see that it is being looked into. Detection keeps watching the scope and can still escalate or resolve it.",
  },
  resolve: {
    title: "Resolve this anomaly",
    button: "Resolve",
    help: "Closes the anomaly. A new anomaly opens if the spend stays unusual.",
  },
  expected: {
    title: "Mark this anomaly as expected",
    button: "Mark expected",
    help: "Closes the anomaly and keeps its window out of the scope's future baseline, so a planned spike does not raise the expected amount.",
  },
};

export const actionErrorMessage = (err) => {
  if (err?.response?.status === 409) {
    return "The anomaly's status changed and no longer allows this action. Close this dialog to see its current status.";
  }
  return err?.response?.data?.errors?.[0]?.detail || "The action failed. Try again.";
};

const ActionDialog = ({ action, onClose, onConfirm }) => {
  const [reason, setReason] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    setReason("");
    setError("");
  }, [action]);

  const spec = ACTIONS[action];
  if (!spec) return null;

  const confirm = async () => {
    setSaving(true);
    setError("");
    try {
      await onConfirm(reason.trim());
    } catch (err) {
      setError(actionErrorMessage(err));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open onClose={() => !saving && onClose()} aria-labelledby="spend-anomaly-action-title" fullWidth maxWidth="sm">
      <DialogTitle id="spend-anomaly-action-title">{spec.title}</DialogTitle>
      <DialogContent>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          {spec.help}
        </Typography>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        <TextField
          label="Reason (optional)"
          value={reason}
          onChange={(e) => setReason(e.target.value)}
          fullWidth
          multiline
          minRows={2}
          autoFocus
          inputProps={{ maxLength: 1000 }}
        />
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <Button variant="contained" onClick={confirm} disabled={saving}>
          {spec.button}
        </Button>
      </DialogActions>
    </Dialog>
  );
};

export default ActionDialog;
