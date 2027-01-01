import React, { useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Chip, Link, Stack, Typography } from "@mui/material";
import ConfirmationDialog from "../common/ConfirmationDialog";
import { integrityService } from "../../services/integrityService";
import { apiError } from "../coding-agents/format";
import { COMBINED, flagText, hides, notWatchedText, reasons, subjectName } from "./integrityText";

export const Details = ({ children }) => (
  <Typography variant="caption" color="text.secondary" component="div">
    {children}
  </Typography>
);

/** What an alert or version is about. */
export const Subject = ({ of, children }) => (
  <>
    {children || subjectName(of)}
    {of.display_server && <Details>Server: {of.display_server}</Details>}
    {notWatchedText(of.watch) && <Details>{notWatchedText(of.watch)}</Details>}
  </>
);

export const Reasons = ({ of }) => (
  <Stack direction="row" spacing={0.5} useFlexGap sx={{ flexWrap: "wrap" }}>
    {reasons(of).map((text) => (
      <Chip key={text} size="small" variant="outlined" color={(of.flags || []).some((f) => flagText(f) === text && hides([f])) ? "error" : "default"} label={text} sx={{ height: "auto", minHeight: 24, "& .MuiChip-label": { whiteSpace: "normal" } }} />
    ))}
  </Stack>
);

/**
 * What a user can do about a tool or file, after a question: ask("approve" or
 * "watch", what, run) opens it, and run does it.
 */
export const useIntegrityActions = (onDone) => {
  const [question, setQuestion] = useState(null);
  const [error, setError] = useState("");
  const run = async () => {
    const { action } = question;
    setQuestion(null);
    setError("");
    try {
      await action();
      onDone();
    } catch (err) {
      const { alert_id: alertId, flags } = err?.response?.data || {};
      if (err?.response?.status !== 409 || !flags?.length) {
        setError(apiError(err, "The change could not be made."));
        return;
      }
      setError(
        <>
          Not approved, because there is a new reason to look at it: {flags.map(flagText).join(", ")}.{" "}
          {alertId ? <Link component={RouterLink} to={`/admin/integrity-alerts/${alertId}`} color="inherit">Look at the alert</Link> : "Look at it"} before you
          approve it.
        </>,
      );
      onDone();
    }
  };
  const approve = (of, action) =>
    setQuestion({
      action,
      buttonLabel: "Approve",
      title: `Approve this version of ${subjectName(of)}?`,
      message: [
        `It opens no more alerts in namespace ${of.namespace}, whoever uses it.`,
        of.kind === "instruction_file" &&
          "Only a new path that hides text opens one again.",
        hides(of.flags) && "It hides text from people who read it. Look at the text first.",
        (of.flags || []).includes(COMBINED) &&
          "The agent sends all its instruction files as one text, so AI Studio cannot name the file. Approving covers the whole set.",
      ]
        .filter(Boolean)
        .join(" "),
    });
  const watch = (of, versionId, watched) =>
    setQuestion({
      action: () => integrityService.watch(versionId, watched),
      buttonLabel: watched ? "Watch" : "Stop watching",
      title: `${watched ? "Watch" : "Stop watching"} ${subjectName(of)}?`,
      message: watched
        ? "The next call with a version that is not approved opens an alert. Sessions from the time it was not watched are not added to its alerts later."
        : `Changes of this tool open no alerts any more, and the alerts it has get no new sessions, for this server, agent type and namespace only. Hidden text still does both, and all versions are still recorded.`,
    });
  const dialog = (
    <ConfirmationDialog
      open={!!question}
      title={question?.title}
      message={question?.message}
      confirmText=""
      buttonLabel={question?.buttonLabel}
      onConfirm={run}
      onCancel={() => setQuestion(null)}
      iconName="triangle-exclamation"
    />
  );
  return { approve, watch, dialog, error };
};
