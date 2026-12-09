import React, { useState } from "react";
import {
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  IconButton,
  Tooltip,
  Typography,
} from "@mui/material";
import VisibilityIcon from "@mui/icons-material/Visibility";
import VisibilityOffIcon from "@mui/icons-material/VisibilityOff";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import { errorText } from "../../services/projectsPortalService";

const MASK = "••••••••••••••••";

/**
 * A key: its id, the secret masked, and reveal, copy and rotate. The page
 * holds no secret at rest: loadSecret() fetches it only when the user asks
 * to see or copy it, and hiding it drops it again. A rotation shows the new
 * secret once, revealed, so it can be copied straight away.
 *
 * Props: keyId, label (e.g. "project key"), loadSecret() -> Promise<string>,
 * onRotate() -> Promise<{key_id, secret}> (omit to hide Rotate),
 * rotateDisabled, onError(message), initialSecret (a key just created,
 * shown once).
 */
const KeyField = ({ keyId, label, loadSecret, onRotate, rotateDisabled, onError, initialSecret }) => {
  const [secret, setSecret] = useState(initialSecret || null);
  const [busy, setBusy] = useState(false);
  const [confirmRotate, setConfirmRotate] = useState(false);

  const fetchSecret = async () => {
    setBusy(true);
    try {
      return await loadSecret();
    } catch (error) {
      onError?.(errorText(error, `Could not read your ${label}`));
      return null;
    } finally {
      setBusy(false);
    }
  };

  const toggle = async () => {
    if (secret) {
      setSecret(null);
      return;
    }
    const value = await fetchSecret();
    if (value) setSecret(value);
  };

  const copy = async () => {
    // Copying does not reveal: the secret goes to the clipboard only.
    const value = secret || (await fetchSecret());
    if (value && navigator.clipboard?.writeText) {
      navigator.clipboard.writeText(value).catch(() => undefined);
    }
  };

  const rotate = async () => {
    setConfirmRotate(false);
    setBusy(true);
    try {
      const key = await onRotate();
      setSecret(key?.secret || null);
    } catch (error) {
      onError?.(errorText(error, `Could not rotate your ${label}`));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Box>
      <Box sx={{ display: "flex", alignItems: "center", gap: 1, flexWrap: "wrap" }}>
        <Typography
          component="code"
          variant="body2"
          data-testid="key-value"
          sx={{
            fontFamily: "monospace",
            bgcolor: "action.hover",
            px: 1.5,
            py: 1,
            borderRadius: 1,
            flexGrow: 1,
            wordBreak: "break-all",
          }}
        >
          {secret || MASK}
        </Typography>
        <Tooltip title={secret ? `Hide ${label}` : `Show ${label}`}>
          <span>
            <IconButton aria-label={secret ? `Hide ${label}` : `Show ${label}`} size="small" onClick={toggle} disabled={busy}>
              {secret ? <VisibilityOffIcon fontSize="small" /> : <VisibilityIcon fontSize="small" />}
            </IconButton>
          </span>
        </Tooltip>
        <Tooltip title={`Copy ${label}`}>
          <span>
            <IconButton aria-label={`Copy ${label}`} size="small" onClick={copy} disabled={busy}>
              <ContentCopyIcon fontSize="small" />
            </IconButton>
          </span>
        </Tooltip>
        {onRotate && (
          <Button size="small" variant="outlined" onClick={() => setConfirmRotate(true)} disabled={busy || rotateDisabled}>
            Rotate
          </Button>
        )}
      </Box>
      {keyId && (
        <Typography variant="caption" color="text.secondary">
          Key ID: {keyId}
        </Typography>
      )}
      <Dialog open={confirmRotate} onClose={() => setConfirmRotate(false)}>
        <DialogTitle>Rotate your {label}?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            You get a new key, and the current one stops working at once. Anything still using it
            will be refused until you update it.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setConfirmRotate(false)}>Cancel</Button>
          <Button onClick={rotate} color="error">
            Rotate
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  );
};

export default KeyField;
