import React, { useCallback, useState } from "react";
import { Alert, Box, Button, CircularProgress, Dialog, DialogActions, DialogContent, DialogTitle, Typography } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName } from "../coding-agents/format";
import ChangeList from "./ChangeList";
import { policyProblems } from "./PolicyPreview";
import { useLoaded } from "./useAgentPolicies";
import usePolicyConfirmation from "./usePolicyConfirmation";

class OtherVersionError extends Error {}

const Problems = ({ lines }) => (
  <Alert severity="error" sx={{ mb: 2 }}>
    {lines.map((line) => (
      <div key={line}>{line}</div>
    ))}
  </Alert>
);

/**
 * Shows what publishing the policy in text changes, and publishes it. base is
 * the version that the editor started from. The API publishes over any current
 * version, so the dialog checks first that it is still the one it compared
 * with. onPublished gets the new version.
 */
const PublishDialog = ({ id, text, base, catalog, onClose, onPublished }) => {
  const load = useCallback(() => agentPolicyService.preview(id, text), [id, text]);
  const { data, error, reload } = useLoaded(load);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(null);
  const confirmation = usePolicyConfirmation();
  const current = data?.current_version || "";
  const agents = (data?.agents || []).filter((a) => a.assigned);

  const publish = async () => {
    setBusy(true);
    setFailed(null);
    try {
      const done = await confirmation.run(async (confirmed) => {
        const policy = await agentPolicyService.get(id);
        if ((policy.current_version || "") !== current) throw new OtherVersionError();
        return agentPolicyService.publish(id, text, confirmed);
      });
      if (done) {
        onPublished(done);
        return;
      }
    } catch (err) {
      if (err instanceof OtherVersionError) await reload();
      else setFailed(policyProblems(err, "Could not publish the policy."));
    }
    setBusy(false);
  };

  return (
    <>
      <Dialog open onClose={busy ? undefined : onClose} fullWidth maxWidth="md">
        <DialogTitle>Publish policy</DialogTitle>
        <DialogContent>
          {failed && <Problems lines={failed} />}
          {error && <Problems lines={policyProblems(error, "Could not load the changes.")} />}
          {!data && !error && <CircularProgress size={24} />}
          {data && (
            <>
              {current !== base && (
                <Alert severity="warning" sx={{ mb: 2 }}>
                  Version {current} was published after you opened the editor. If you publish, your policy replaces it. The
                  changes below are the ones from version {current}.
                </Alert>
              )}
              {data.note && (
                <Alert severity="info" sx={{ mb: 2 }}>
                  {data.note}
                </Alert>
              )}
              {agents.length === 0 && (
                <Typography variant="body2">The policy is not assigned, so nothing changes for agents.</Typography>
              )}
              {agents.map((a) => (
                <Box key={a.agent_type} sx={{ mb: 3 }} data-testid={`publish-${a.agent_type}`}>
                  <Typography variant="headingSmall" component="h3" sx={{ mb: 1 }}>
                    {agentTypeName(a.agent_type, catalog)}
                  </Typography>
                  {a.refused && <Typography variant="body2">It gets no settings: {a.refused}</Typography>}
                  <ChangeList changes={a.changes || []} currentVersion={current} />
                </Box>
              ))}
            </>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <PrimaryButton onClick={publish} disabled={busy || !data || Boolean(error)}>
            Publish
          </PrimaryButton>
        </DialogActions>
      </Dialog>
      {confirmation.dialog}
    </>
  );
};

export default PublishDialog;
