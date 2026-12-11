import React, { useEffect, useState } from "react";
import {
  Alert,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Radio,
  RadioGroup,
  Stack,
  TextField,
  Typography,
} from "@mui/material";
import ScopePicker from "./ScopePicker";
import { formatScope } from "./format";

// Creates or edits a mute: the scope (create only), when it starts (now or
// later; a running mute keeps its start), when it ends and a reason. A muted
// scope is not evaluated for a window the mute overlaps.

// "2026-03-10T14:30" in the browser's time zone, for datetime-local inputs.
export const toLocalInput = (iso) => {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
};

export const fromLocalInput = (value) => {
  if (!value) return null;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? null : d;
};

/**
 * The field errors of a mute form at now; an empty object when valid.
 * editingStart is false for a running mute, whose start is fixed.
 */
export const validateMute = (form, { now = new Date(), creating, editingStart }) => {
  const errors = {};
  if (creating && form.scopeType !== "org" && !form.scopeId) errors.scope = "Choose what to mute.";
  const start = form.startNow && creating ? now : fromLocalInput(form.startsAt);
  if (editingStart && !(form.startNow && creating)) {
    if (!start) errors.startsAt = "Enter when the mute starts.";
    else if (start.getTime() < now.getTime() - 60e3) errors.startsAt = "The start is in the past.";
  }
  const end = fromLocalInput(form.endsAt);
  if (!end) errors.endsAt = "Enter when the mute ends.";
  else if (start && end.getTime() <= start.getTime()) errors.endsAt = "The end must be after the start.";
  else if (end.getTime() <= now.getTime()) errors.endsAt = "The end is in the past.";
  if (!form.reason.trim()) errors.reason = "A reason is required.";
  else if (form.reason.length > 1000) errors.reason = "The reason is longer than 1000 characters.";
  return errors;
};

const emptyForm = () => ({ scopeType: "app", scopeId: "", startNow: true, startsAt: "", endsAt: "", reason: "" });

const formOf = (mute) => {
  if (!mute) return emptyForm();
  const m = mute.attributes;
  return {
    scopeType: m.scope_type,
    scopeId: String(m.scope_id || ""),
    startNow: false,
    startsAt: toLocalInput(m.starts_at),
    endsAt: toLocalInput(m.ends_at),
    reason: m.reason || "",
  };
};

/**
 * mute is null to create one. onSave(attributes) returns a promise and
 * rejects with the API error.
 */
const MuteDialog = ({ open, mute, teamScope, onClose, onSave }) => {
  const creating = !mute;
  const running = mute?.attributes?.status === "active";
  const [form, setForm] = useState(emptyForm);
  const [errors, setErrors] = useState({});
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (open) {
      setForm(formOf(mute));
      setErrors({});
      setError("");
    }
  }, [open, mute]);

  const set = (patch) => setForm((f) => ({ ...f, ...patch }));

  const save = async () => {
    const found = validateMute(form, { creating, editingStart: !running });
    setErrors(found);
    if (Object.keys(found).length) return;
    const attrs = { ends_at: fromLocalInput(form.endsAt).toISOString(), reason: form.reason.trim() };
    if (creating) {
      attrs.scope_type = form.scopeType;
      attrs.scope_id = form.scopeType === "org" ? 0 : Number(form.scopeId);
      if (!form.startNow) attrs.starts_at = fromLocalInput(form.startsAt).toISOString();
    } else if (!running) {
      attrs.starts_at = fromLocalInput(form.startsAt).toISOString();
    }
    setSaving(true);
    setError("");
    try {
      await onSave(attrs);
    } catch (err) {
      setError(err.response?.data?.errors?.[0]?.detail || "Could not save the mute.");
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open={open} onClose={() => !saving && onClose()} aria-labelledby="mute-dialog-title" fullWidth maxWidth="sm">
      <DialogTitle id="mute-dialog-title">{creating ? "Mute a scope" : "Edit mute"}</DialogTitle>
      <DialogContent>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          While muted, the scope is not evaluated, so a planned spike (a load test, a launch) raises no anomaly. An open
          anomaly of the scope stays as it is.
        </Typography>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        <Stack spacing={2} sx={{ pt: 1 }}>
          {creating ? (
            <ScopePicker
              value={{ scopeType: form.scopeType, scopeId: form.scopeId }}
              onChange={set}
              teamScope={teamScope}
              error={errors.scope}
            />
          ) : (
            <Typography variant="body1">{formatScope(mute.attributes)}</Typography>
          )}
          {creating && (
            <RadioGroup
              row
              aria-label="When the mute starts"
              value={form.startNow ? "now" : "later"}
              onChange={(e) => set({ startNow: e.target.value === "now" })}
            >
              <FormControlLabel value="now" control={<Radio />} label="Start now" />
              <FormControlLabel value="later" control={<Radio />} label="Start later" />
            </RadioGroup>
          )}
          {((creating && !form.startNow) || (!creating && !running)) && (
            <TextField
              label="Starts"
              type="datetime-local"
              value={form.startsAt}
              onChange={(e) => set({ startsAt: e.target.value })}
              InputLabelProps={{ shrink: true }}
              error={Boolean(errors.startsAt)}
              helperText={errors.startsAt || " "}
            />
          )}
          <TextField
            label="Ends"
            type="datetime-local"
            value={form.endsAt}
            onChange={(e) => set({ endsAt: e.target.value })}
            InputLabelProps={{ shrink: true }}
            error={Boolean(errors.endsAt)}
            helperText={errors.endsAt || (running ? "The mute is running; only its end and reason can change." : " ")}
          />
          <TextField
            label="Reason"
            value={form.reason}
            onChange={(e) => set({ reason: e.target.value })}
            multiline
            minRows={2}
            required
            inputProps={{ maxLength: 1000 }}
            error={Boolean(errors.reason)}
            helperText={errors.reason || " "}
          />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <Button variant="contained" onClick={save} disabled={saving}>
          {creating ? "Mute" : "Save"}
        </Button>
      </DialogActions>
    </Dialog>
  );
};

export default MuteDialog;
