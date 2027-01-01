import React, { useState } from "react";
import { Alert, Checkbox, Dialog, DialogActions, DialogContent, DialogTitle, FormControlLabel, Stack, Typography } from "@mui/material";
import { DangerButton, SecondaryOutlineButton } from "../../styles/sharedStyles";
import { NEXT_CHECK, daysText, nameOf, recordsText, utcDate, utcTime } from "./text";

const countText = ({ dataset, records, more_records: more, up_to: upTo }) => {
  const name = nameOf(dataset);
  if (records === null) return `Counting took too long, so it isn't known how many ${name} this deletes.`;
  if (more && upTo) return `More than ${recordsText(records)} are that old, and are deleted.`;
  if (more) return `This deletes more than ${recordsText(records)}.`;
  if (records === 0) return `No ${name} are that old now, so nothing is deleted yet.`;
  return `This deletes ${upTo ? "up to " : ""}${recordsText(records)}.`;
};

const startText = (purge) => {
  const reason = purge.reason.replace(/\.$/, "");
  switch (purge.state) {
    case "waiting":
      return `It can't start now: ${reason}${purge.waiting_until ? ` (until ${utcTime(purge.waiting_until)})` : ""}.`;
    case "failed":
      return `The last check failed, and nothing is deleted until one succeeds: ${reason}.`;
    case "overdue":
      return "No replica has reported a check lately. Nothing is deleted until one does.";
    default:
      // The purge can have to wait for something that isn't known before its next check.
      return `It can start ${NEXT_CHECK}, or later if something is still waiting: this page shows why.`;
  }
};

/**
 * Asks for the consent to delete what a new period lets go of. preview is the
 * server's answer for that period, and stored the setting before.
 * Rendered only while it asks, so that each time starts without the consent.
 */
const ConfirmRetentionDialog = ({ stored, preview, purge, busy, onConfirm, onCancel }) => {
  const [agreed, setAgreed] = useState(false);
  const name = nameOf(preview.dataset);
  const compliance = preview.dataset === "compliance_events";
  const before = stored.days_in_effect === null ? "All of them are kept now." : `Now it is ${daysText(stored.days_in_effect)}.`;
  return (
    <Dialog open onClose={busy ? undefined : onCancel} maxWidth="sm" fullWidth aria-labelledby="confirm-retention-title">
      <DialogTitle id="confirm-retention-title">
        Delete {name} after {daysText(preview.days)}?
      </DialogTitle>
      <DialogContent>
        <Stack spacing={2}>
          <Alert severity="warning">
            <strong>{countText(preview)}</strong> Deleted records can&apos;t be restored.
          </Alert>
          <Typography variant="body2">
            {`Deleted are ${name} from before ${utcDate(preview.cutoff)} (UTC). `}
            {preview.oldest && `The oldest is from ${utcDate(preview.oldest)}. `}
            {before}
          </Typography>
          {preview.up_to && (
            <Typography variant="body2">
              Some of them can stay for now: those of a day whose daily total has to be repaired first.
            </Typography>
          )}
          <Typography variant="body2">
            {startText(purge)} It goes on every day: {name} are deleted once they are older than {daysText(preview.days)}.
          </Typography>
          <Typography variant="body2">
            {preview.dataset === "llm_chat_records" &&
              "Chat records are first added up into daily totals, so their deletion can start later than that of other records. "}
            With a lot of history, removing everything can take many hours.
          </Typography>
          {preview.warnings.length > 0 && (
            <div>
              <Typography variant="body2">What shows less from then on:</Typography>
              <ul style={{ margin: 0 }}>
                {preview.warnings.map((w) => (
                  <Typography key={w.consumer} component="li" variant="body2">
                    {w.message}
                  </Typography>
                ))}
              </ul>
            </div>
          )}
          {compliance && (
            <FormControlLabel
              control={<Checkbox checked={agreed} disabled={busy} onChange={(e) => setAgreed(e.target.checked)} />}
              label="I confirm that compliance events may be deleted after this period, and that they are then missing as evidence."
            />
          )}
        </Stack>
      </DialogContent>
      <DialogActions>
        <SecondaryOutlineButton onClick={onCancel} disabled={busy}>
          Cancel
        </SecondaryOutlineButton>
        <DangerButton onClick={onConfirm} disabled={busy || (compliance && !agreed)}>
          Save and delete
        </DangerButton>
      </DialogActions>
    </Dialog>
  );
};

export default ConfirmRetentionDialog;
