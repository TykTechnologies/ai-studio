import React, { useState } from "react";
import { Alert, Box, Typography } from "@mui/material";
import ConfirmationDialog from "../common/ConfirmationDialog";
import { SecondaryOutlineButton } from "../../styles/sharedStyles";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import { agentPolicyService } from "../../services/agentPolicyService";
import { apiError, formatTime } from "../coding-agents/format";
import { teamsText } from "./assignmentText";
import usePolicyConfirmation from "./usePolicyConfirmation";

/**
 * The active rollout of a policy, with completing and cancelling it. onEnded
 * gets a message about either, also when it is refused: someone else may have
 * ended the rollout.
 */
const PolicyRollout = ({ policy, rollout, teams, onEnded }) => {
  const { can } = usePermissions();
  const [asking, setAsking] = useState("");
  const [busy, setBusy] = useState(false);
  const confirmation = usePolicyConfirmation();
  const names = teamsText(rollout.group_ids, teams);
  const { version } = rollout;
  const old = policy.current_version;

  const end = async () => {
    const completes = asking === "complete";
    setAsking("");
    setBusy(true);
    try {
      const done = completes
        ? await confirmation.run((confirmed) => agentPolicyService.completeRollout(policy.id, rollout.id, confirmed))
        : await agentPolicyService.cancelRollout(policy.id, rollout.id);
      if (done) {
        const text = completes
          ? `Version ${version} is now the current version.`
          : `The rollout of version ${version} is cancelled. Everyone gets version ${old}.`;
        onEnded({ severity: "success", lines: [text] });
      }
    } catch (err) {
      onEnded({ severity: "error", lines: [apiError(err, "Could not end the rollout.")] });
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <Alert severity="info" sx={{ mb: 2 }} data-testid="policy-rollout">
        <Typography variant="body2">
          Version {version} goes to some teams first: {names}. Everyone else gets version {old}.
        </Typography>
        <Typography variant="body2">
          Started {formatTime(rollout.created_at)}
          {rollout.created_by_name && ` by ${rollout.created_by_name}`}. Nothing else can be published until it ends.
        </Typography>
        {can(P.POLICY_PACKS_PUBLISH) && (
          <Box sx={{ display: "flex", gap: 1, mt: 1 }}>
            <SecondaryOutlineButton onClick={() => setAsking("complete")} disabled={busy}>
              Complete rollout
            </SecondaryOutlineButton>
            <SecondaryOutlineButton onClick={() => setAsking("cancel")} disabled={busy}>
              Cancel rollout
            </SecondaryOutlineButton>
          </Box>
        )}
      </Alert>
      <ConfirmationDialog
        open={asking !== ""}
        title={asking === "cancel" ? "Cancel the rollout" : "Complete the rollout"}
        message={
          asking === "cancel"
            ? `${names} go back to version ${old}. Version ${version} stays in the list of versions.`
            : `Version ${version} replaces version ${old} for everyone who gets the policy.`
        }
        buttonLabel={asking === "cancel" ? "End rollout" : "Complete"}
        cancelLabel="Back"
        onConfirm={end}
        onCancel={() => setAsking("")}
        iconName="hexagon-exclamation"
        iconColor="background.iconWarningDefault"
        borderColor="border.neutralDefault"
      />
      {confirmation.dialog}
    </>
  );
};

export default PolicyRollout;
