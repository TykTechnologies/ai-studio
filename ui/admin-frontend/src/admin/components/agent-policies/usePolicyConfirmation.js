import React, { useCallback, useRef, useState } from "react";
import {
  Box,
  Button,
  Checkbox,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Typography,
} from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { agentTypeName } from "../coding-agents/format";
import useAgentTypeCatalog from "../coding-agents/useAgentTypeCatalog";
import WarningList from "./WarningList";

const ConfirmDialog = ({ reports, catalog, onConfirm, onCancel }) => {
  const [checked, setChecked] = useState([]);
  const toggle = (id) => setChecked((old) => (old.includes(id) ? old.filter((t) => t !== id) : [...old, id]));
  return (
    <Dialog open onClose={onCancel} fullWidth maxWidth="md">
      <DialogTitle>Confirm the policy for these agents</DialogTitle>
      <DialogContent>
        {reports.map((r) => {
          const name = agentTypeName(r.agent_type, catalog);
          return (
            <Box key={r.agent_type} sx={{ mb: 3 }} data-testid={`confirm-${r.agent_type}`}>
              <Typography variant="headingSmall" component="h3">
                {name}
              </Typography>
              {r.refused && <Typography variant="body2">It gets no settings: {r.refused}</Typography>}
              {r.not_enforced?.length > 0 && (
                <>
                  <Typography variant="body2">Locked in the policy, but not enforced:</Typography>
                  <WarningList warnings={r.not_enforced} />
                </>
              )}
              {r.may_fail?.length > 0 && (
                <>
                  <Typography variant="body2">This can stop agents from working:</Typography>
                  <WarningList warnings={r.may_fail} />
                </>
              )}
              <FormControlLabel
                control={<Checkbox checked={checked.includes(r.agent_type)} onChange={() => toggle(r.agent_type)} />}
                label={`I accept this for ${name}`}
              />
            </Box>
          );
        })}
      </DialogContent>
      <DialogActions>
        <Button onClick={onCancel}>Cancel</Button>
        <PrimaryButton onClick={() => onConfirm(checked)} disabled={checked.length < reports.length}>
          Continue
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

/**
 * For requests that put a policy in force. The API answers 409 with
 * needs_confirmation if an agent type does not enforce all that the policy
 * locks, or may not work with it. run(request) then asks, and calls request
 * again with the agent types that the admin confirmed so far. It returns what
 * request returns, or null if the admin cancelled, and passes on every other
 * error. request must send the same policy each time. Render dialog in the
 * page.
 */
const usePolicyConfirmation = () => {
  const catalog = useAgentTypeCatalog();
  const [reports, setReports] = useState(null);
  const answer = useRef(null);

  const run = useCallback(async (request) => {
    let confirmed = [];
    for (;;) {
      try {
        return await request(confirmed);
      } catch (err) {
        const needed = err?.response?.status === 409 && err.response.data?.needs_confirmation;
        if (!needed?.length) throw err;
        const more = await new Promise((resolve) => {
          answer.current = resolve;
          setReports(needed);
        });
        setReports(null);
        if (!more) return null;
        // The API only names those that are not confirmed yet.
        confirmed = [...confirmed, ...more];
      }
    }
  }, []);

  const dialog = reports && (
    <ConfirmDialog
      key={reports.map((r) => r.agent_type).join()}
      reports={reports}
      catalog={catalog}
      onConfirm={(types) => answer.current(types)}
      onCancel={() => answer.current(null)}
    />
  );
  return { run, dialog };
};

export default usePolicyConfirmation;
