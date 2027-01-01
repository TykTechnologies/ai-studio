import React from "react";
import { Alert, Stack, Typography } from "@mui/material";
import { NAMES, NEXT_CHECK, daysText, goesOn, nameOf, utcTime } from "./text";

const describe = ({ state, step, dataset, reason }) => {
  switch (state) {
    case "off":
      return reason
        ? ["warning", `No data set has a period, so nothing expires. Adding late chat records to their daily totals is held up: ${reason}`]
        : ["info", "No data set has a period, so nothing is deleted."];
    case "pending":
      return ["info", `The next check is ${NEXT_CHECK}.`];
    case "overdue":
      return ["warning", "No replica has reported a check for more than 30 minutes, so nothing may be deleted. Look for \"Retention\" in the logs of AI Studio."];
    case "running":
      if (step === "summarising") return ["info", "Running: preparing daily totals of chat records. Their deletion comes after that."];
      return ["info", step === "deleting" ? `Running: deleting ${nameOf(dataset)}.` : "Running."];
    case "waiting":
      return ["warning", `Nothing is deleted for now: ${reason}`];
    case "failed":
      return ["error", `The last check failed: ${reason}`];
    default:
      return ["info", `The last check is finished. The next one is ${NEXT_CHECK}.`];
  }
};

/** What the purge does now. "idle" says nothing of a data set whose run failed, so that is added. */
const PurgeStatus = ({ purge, datasets }) => {
  const [severity, text] = describe(purge);
  const failed = datasets.filter((d) => d.last_runs.some((r) => r.outcome === "failed" && goesOn(d, r))).map((d) => NAMES[d.dataset]);
  const totals = purge.daily_totals;
  return (
    <Stack spacing={1}>
      <Alert severity={severity} sx={{ overflowWrap: "anywhere" }}>
        {text}
        {purge.waiting_until && ` It goes on by itself after ${utcTime(purge.waiting_until)}.`}
      </Alert>
      {failed.length > 0 && <Alert severity="error">The last run failed for: {failed.join(", ")}. See below.</Alert>}
      {totals && (
        <Typography variant="body2">
          Daily totals of chat records: {daysText(totals.days_done)} done, {totals.days_left > 0 ? "at most " : ""}
          {daysText(totals.days_left)} left.
        </Typography>
      )}
      {purge.checked_at && (
        <Typography variant="body2" color="text.secondary">
          Last report: {utcTime(purge.checked_at)}
          {purge.replica && `, from ${purge.replica}`}
        </Typography>
      )}
    </Stack>
  );
};

export default PurgeStatus;
