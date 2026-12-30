import React, { useCallback, useState } from "react";
import {
  Alert,
  Autocomplete,
  Box,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Radio,
  RadioGroup,
  TextField,
  Typography,
} from "@mui/material";
import { useEdition } from "../../context/EditionContext";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName } from "../coding-agents/format";
import ChangeList from "./ChangeList";
import { isMachineOnly } from "./machineOnly";
import { policyProblems } from "./PolicyPreview";
import { useLoaded, useTeams } from "./useAgentPolicies";
import WarningList, { exposures } from "./WarningList";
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
 * with. onPublished gets the new version. The Enterprise Edition can give it to
 * some teams first; then onStarted gets the rollout and its teams.
 */
const PublishDialog = ({ id, text, base, catalog, onClose, onPublished, onStarted }) => {
  const load = useCallback(() => agentPolicyService.preview(id, text), [id, text]);
  const { data, error, reload } = useLoaded(load);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(null);
  const [staged, setStaged] = useState(false);
  const [chosen, setChosen] = useState([]);
  const confirmation = usePolicyConfirmation();
  const { isEnterprise } = useEdition();
  const current = data?.current_version || "";
  const teams = useTeams(isEnterprise && current !== "");
  const agents = (data?.agents || []).filter((a) => a.assigned);

  const publish = async () => {
    setBusy(true);
    setFailed(null);
    try {
      const done = await confirmation.run(async (confirmed) => {
        const policy = await agentPolicyService.get(id);
        if ((policy.current_version || "") !== current) throw new OtherVersionError();
        if (!staged) return agentPolicyService.publish(id, text, confirmed);
        return agentPolicyService.startRollout(id, text, chosen.map((g) => g.id), confirmed);
      });
      if (done) {
        if (staged) onStarted(done, chosen);
        else onPublished(done);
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
              {teams.length > 0 && (
                <Box sx={{ mb: 3 }}>
                  <RadioGroup
                    aria-label="Who gets it"
                    value={staged ? "teams" : "everyone"}
                    onChange={(_, value) => setStaged(value === "teams")}
                  >
                    <FormControlLabel value="everyone" control={<Radio />} label="Everyone who gets the policy" />
                    <FormControlLabel value="teams" control={<Radio />} label="Some teams first" />
                  </RadioGroup>
                  {staged && (
                    <Autocomplete
                      multiple
                      options={teams}
                      value={chosen}
                      getOptionLabel={(g) => g.name || `#${g.id}`}
                      isOptionEqualToValue={(a, b) => a.id === b.id}
                      onChange={(_, value) => setChosen(value)}
                      renderInput={(props) => (
                        <TextField
                          {...props}
                          label="Teams"
                          helperText={`Their members get the new version wherever the policy applies to them. Everyone else keeps version ${current} until you complete the rollout. Until then, nothing else can be published.`}
                        />
                      )}
                    />
                  )}
                </Box>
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
                  {staged && isMachineOnly(a.agent_type) && (
                    <Typography variant="body2" sx={{ mb: 1 }}>
                      Teams make no difference here: a machine gets the new version when you install its files there.
                    </Typography>
                  )}
                  {exposures(a.warnings).length > 0 && (
                    <Alert severity="warning" sx={{ mb: 1 }}>
                      No policy can lock this:
                      <WarningList warnings={exposures(a.warnings)} />
                    </Alert>
                  )}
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
          <PrimaryButton onClick={publish} disabled={busy || !data || Boolean(error) || (staged && chosen.length === 0)}>
            {staged ? "Start rollout" : "Publish"}
          </PrimaryButton>
        </DialogActions>
      </Dialog>
      {confirmation.dialog}
    </>
  );
};

export default PublishDialog;
