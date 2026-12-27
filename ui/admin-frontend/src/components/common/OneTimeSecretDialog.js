import React from "react";
import { Dialog } from "@mui/material";

/**
 * A Dialog that shows a key or secret which cannot be shown again. While it
 * does (`secretShown`), a click outside and Escape do not close it: only its
 * own button does, so the secret is not lost by accident. Without one it is
 * an ordinary Dialog.
 */
const OneTimeSecretDialog = ({ secretShown, onClose, ...props }) => (
  <Dialog {...props} onClose={secretShown ? undefined : onClose} />
);

export default OneTimeSecretDialog;
