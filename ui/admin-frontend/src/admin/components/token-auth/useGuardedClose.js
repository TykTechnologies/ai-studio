import React, { useState } from "react";
import { UnsavedChangesDialog } from "../../../components/unsaved-changes";

// Closing a token-auth dialog (backdrop, Escape or Cancel) with unsaved edits
// asks first. Returns the close handler and the prompt to render. The prompt
// is local, so discarding a dialog's edits leaves the page's own guard alone.
const useGuardedClose = (dirty, onClose) => {
  const [asking, setAsking] = useState(false);
  const requestClose = () => (dirty ? setAsking(true) : onClose());
  const prompt = <UnsavedChangesDialog open={asking} onStay={() => setAsking(false)} onLeave={onClose} />;
  return [requestClose, prompt];
};

export default useGuardedClose;
