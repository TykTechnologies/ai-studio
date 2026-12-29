import React, { useState } from "react";
import { Alert, Box, Button, Typography } from "@mui/material";
import { isMemberApp } from "../apps/AppProject";
import { AgentTokenApproval } from "../token-auth/AppTokenClient";
import { approveAgentKey, errorDetail } from "../../services/agentIdentityService";
import { awaitsTokenApproval } from "../../../utils/appStatus";

/** An agent outside a project whose own generated key awaits approval. */
const KeyApproval = ({ appId, canApprove, canReject, onApproved, onReject }) => {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const approve = async () => {
    setBusy(true);
    setError("");
    try {
      await approveAgentKey(appId);
      onApproved();
    } catch (e) {
      setError(errorDetail(e, "The agent could not be approved."));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Alert severity="warning" data-testid="agent-key-pending" sx={{ mb: 2 }}>
      <Typography variant="body2" sx={{ mb: 1 }}>
        This agent awaits approval: its key is off, so its calls are refused. That is so for a new agent, and for one whose
        key was switched off by hand. Approving switches the key on. Review its identity and what it was granted first.
      </Typography>
      {error && (
        <Typography color="error" variant="body2">
          {error}
        </Typography>
      )}
      {(canApprove || canReject) && (
        <Box sx={{ display: "flex", gap: 1 }}>
          {canApprove && (
            <Button variant="contained" size="small" disabled={busy} onClick={approve}>
              Approve
            </Button>
          )}
          {canReject && (
            <Button variant="outlined" color="error" size="small" disabled={busy} onClick={onReject}>
              Reject
            </Button>
          )}
        </Box>
      )}
    </Alert>
  );
};

/**
 * Approve and reject on the page of an agent that awaits approval, by the
 * actions the App's page has. An agent in the token approvals (registered for
 * a client or a SPIFFE ID, or in a project) is decided there: rejecting
 * deletes it, or revokes a project's or one that uses Workload Authorization
 * Grants (onRejected(kept)). One with only its generated key is
 * approved by switching the key on, which takes the write and the publish
 * permission, and rejected by revoking it (onRejectKey, which confirms first).
 */
const AgentApproval = ({ app, canPublish, canWrite, canDelete, onApproved, onRejected, onRejectKey }) =>
  isMemberApp(app.attributes) || awaitsTokenApproval(app.attributes) ? (
    <AgentTokenApproval
      appId={app.id}
      projectAgent={isMemberApp(app.attributes)}
      canApprove={canPublish}
      canReject={canDelete}
      onApproved={onApproved}
      onRejected={onRejected}
    />
  ) : (
    <KeyApproval appId={app.id} canApprove={canWrite && canPublish} canReject={canPublish} onApproved={onApproved} onReject={onRejectKey} />
  );

export default AgentApproval;
