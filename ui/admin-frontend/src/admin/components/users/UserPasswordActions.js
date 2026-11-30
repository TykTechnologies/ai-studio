import React, { useState } from "react";
import {
  Alert,
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  TextField,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { handleApiError } from "../../services/utils/errorHandler";
import { setUserPassword } from "../../services/userService";
import PasswordCriteria from "../../../components/common/PasswordCriteria";
import { meetsPasswordPolicy } from "../../../common/passwordPolicy";

// userHasPassword: service accounts sign in with their API key only, and
// host users through the application AI Studio is embedded in, so neither
// has a password an administrator could set or reset.
export const userHasPassword = (attributes = {}) =>
  attributes.account_type !== "service" && attributes.auth_source !== "host";

// UserPasswordActions: "Set password" (a dialog with password, confirm and
// the policy hints; POST /users/{id}/password) and "Send password reset
// email" (after a confirmation; POST /users/{id}/password-reset). The
// caller gates it on users:write, like the disable switch. onMessage shows
// the outcome as a toast.
const UserPasswordActions = ({ user, isSelf = false, onMessage }) => {
  const [setOpen, setSetOpen] = useState(false);
  const [resetOpen, setResetOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  if (!user || !userHasPassword(user.attributes)) return null;

  const name = user.attributes?.name || user.attributes?.email;
  const mismatch = confirm !== "" && password !== confirm;
  const canSave = meetsPasswordPolicy(password) && password === confirm && !busy;

  const closeSet = () => {
    setSetOpen(false);
    setPassword("");
    setConfirm("");
    setError("");
  };

  const handleSetPassword = async () => {
    setBusy(true);
    setError("");
    try {
      await setUserPassword(user.id, password);
      closeSet();
      onMessage?.(isSelf ? "Your password was changed" : `Password set for ${name}`);
    } catch (err) {
      // setUserPassword already turns the response into the server's message.
      setError(err?.message || "Failed to set the password");
    } finally {
      setBusy(false);
    }
  };

  const handleSendReset = async () => {
    setBusy(true);
    setError("");
    try {
      await apiClient.post(`/users/${user.id}/password-reset`);
      setResetOpen(false);
      onMessage?.(`Password reset email sent to ${user.attributes?.email}`);
    } catch (err) {
      setError(handleApiError(err).message || "Failed to send the password reset email");
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <Box display="flex" gap={1} flexWrap="wrap">
        <Button size="small" variant="outlined" onClick={() => setSetOpen(true)} data-testid="user-set-password">
          Set password
        </Button>
        <Button
          size="small"
          variant="outlined"
          onClick={() => {
            setError("");
            setResetOpen(true);
          }}
          disabled={Boolean(user.attributes?.disabled)}
          data-testid="user-send-password-reset"
        >
          Send password reset email
        </Button>
      </Box>

      <Dialog open={setOpen} onClose={closeSet} fullWidth maxWidth="xs" data-testid="set-password-dialog">
        <DialogTitle>Set password</DialogTitle>
        <DialogContent>
          <DialogContentText sx={{ mb: 1 }}>
            {isSelf
              ? "You are changing your own password. You stay signed in."
              : `Set a new password for ${name}. They are signed out, and any reset link they were sent stops working.`}
          </DialogContentText>
          {error && (
            <Alert severity="error" sx={{ mb: 1 }} data-testid="set-password-error">
              {error}
            </Alert>
          )}
          <TextField
            fullWidth
            margin="dense"
            label="New password"
            type="password"
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            inputProps={{ "data-testid": "set-password-input" }}
          />
          <PasswordCriteria password={password} />
          <TextField
            fullWidth
            margin="dense"
            label="Confirm new password"
            type="password"
            autoComplete="new-password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            error={mismatch}
            helperText={mismatch ? "Passwords do not match" : ""}
            inputProps={{ "data-testid": "set-password-confirm" }}
          />
        </DialogContent>
        <DialogActions>
          <Button onClick={closeSet}>Cancel</Button>
          <Button onClick={handleSetPassword} disabled={!canSave} variant="contained" data-testid="set-password-save">
            Set password
          </Button>
        </DialogActions>
      </Dialog>

      <Dialog open={resetOpen} onClose={() => setResetOpen(false)} data-testid="send-reset-dialog">
        <DialogTitle>Send password reset email?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            {`${user.attributes?.email} gets a link to choose a new password. Their current password keeps working until they use it.`}
          </DialogContentText>
          {error && (
            <Alert severity="error" sx={{ mt: 1 }} data-testid="send-reset-error">
              {error}
            </Alert>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setResetOpen(false)}>Cancel</Button>
          <Button onClick={handleSendReset} disabled={busy} variant="contained" data-testid="send-reset-confirm">
            Send email
          </Button>
        </DialogActions>
      </Dialog>
    </>
  );
};

export default UserPasswordActions;
