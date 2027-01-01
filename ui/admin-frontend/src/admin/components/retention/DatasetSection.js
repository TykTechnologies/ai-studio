import React, { useState } from "react";
import { Alert, FormControlLabel, Radio, RadioGroup, Stack, TextField, Typography } from "@mui/material";
import Section from "../common/Section";
import { apiErrorText } from "../token-auth/tokenAuthApi";
import { retentionService } from "../../services/retentionService";
import { useUnsavedChangesGuard } from "../../../components/unsaved-changes";
import { PrimaryButton } from "../../styles/sharedStyles";
import ConfirmRetentionDialog from "./ConfirmRetentionDialog";
import { NAMES, daysText, goesOn, methodText, nameOf, needsConfirmation, outcomeText, recordsText, utcDate, utcTime, warningsFor } from "./text";

const DESCRIPTIONS = {
  llm_chat_records:
    "One record for each LLM call: tokens, cost, App and user. Before they are deleted, they are added up into daily totals, which keep the usage and cost figures.",
  proxy_logs: "The requests and responses of LLM calls.",
  compliance_events: "What filters and guardrails blocked or changed.",
};

const LastRun = ({ run, again }) => {
  const text = `${methodText(run.method)}, ${utcTime(run.started_at)}: ${recordsText(run.rows_removed)} removed${
    run.method === "late" ? "" : `, from before ${utcDate(run.cutoff)}`
  }. ${outcomeText(run.outcome)}.`;
  if (run.outcome !== "failed") {
    return (
      <Typography variant="body2">
        {text} {run.error}
      </Typography>
    );
  }
  return (
    <Alert severity="error">
      {text}
      <Typography variant="body2" sx={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere", my: 1 }}>
        {run.error}
      </Typography>
      {again
        ? "Each check tries again. This stays here until a later run has something to do."
        : "Everything is kept now, so this isn't tried again."}
    </Alert>
  );
};

/**
 * The period of one data set, with its last runs. stored is its part of
 * /retention-settings. Mounted anew when that was saved, so that the form starts
 * from it.
 */
const DatasetSection = ({ stored, purge, notice, onSaved, onConflict, onUnknown }) => {
  const storedDays = stored.retention_days === null ? "" : String(stored.retention_days);
  const [limited, setLimited] = useState(stored.retention_days !== null);
  const [typed, setTyped] = useState(storedDays);
  const [preview, setPreview] = useState(null); // the confirmation is open
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const dirty = limited !== (stored.retention_days !== null) || (limited && typed !== storedDays);
  useUnsavedChangesGuard(dirty);

  const { dataset, minimum_days: minimum, minimum_set_by: neededBy } = stored;
  const days = Number(typed);
  const valid = !limited || (typed !== "" && Number.isInteger(days) && days >= minimum);
  const minimumText = `at least ${minimum}${neededBy.length > 0 ? `, needed by: ${neededBy.join(", ")}` : ""}`;
  const warnings = limited && valid ? warningsFor(stored.warnings, days) : [];

  const save = async (confirm) => {
    setBusy(true);
    setError("");
    try {
      onSaved(await retentionService.save(dataset, { days: limited ? days : null, updatedAt: stored.updated_at, confirm }));
    } catch (err) {
      const status = err?.response?.status;
      if (status === 409) onConflict(dataset);
      else if (status >= 400 && status < 500) setError(apiErrorText(err, "Failed to save the period."));
      // It can have been saved nevertheless, and then records are deleted soon.
      else onUnknown(dataset, apiErrorText(err, "There was no answer, so the period may have been saved."));
    } finally {
      setPreview(null);
      setBusy(false);
    }
  };

  const submit = async () => {
    if (!needsConfirmation(stored, limited ? days : null)) {
      save(false);
      return;
    }
    setBusy(true);
    setError("");
    try {
      setPreview(await retentionService.preview(dataset, days));
    } catch (err) {
      setError(apiErrorText(err, "Nothing was saved: it could not be determined what this period deletes."));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Section title={NAMES[dataset]} description={DESCRIPTIONS[dataset]} sx={{ mb: 3 }} role="region" aria-label={NAMES[dataset]}>
      <Stack spacing={2} alignItems="flex-start">
        {notice && <Alert severity={notice.severity}>{notice.text}</Alert>}
        {error && <Alert severity="error">{error}</Alert>}
        <RadioGroup value={limited ? "period" : "all"} onChange={(e) => setLimited(e.target.value === "period")}>
          <FormControlLabel value="all" control={<Radio />} disabled={busy} label="Keep everything" />
          <FormControlLabel value="period" control={<Radio />} disabled={busy} label="Delete after a number of days" />
        </RadioGroup>
        {limited && (
          <TextField
            type="number"
            label="Days to keep"
            value={typed}
            disabled={busy}
            onChange={(e) => setTyped(e.target.value)}
            error={dirty && typed !== "" && !valid}
            helperText={`A whole number, ${minimumText}. Whole UTC days are deleted, so records are kept for at least that long.`}
            inputProps={{ min: minimum }}
            sx={{ width: 480, maxWidth: "100%" }}
          />
        )}
        {stored.days_in_effect !== null && stored.days_in_effect !== stored.retention_days && (
          <Alert severity="info">
            {`The minimum has risen since this was saved, so ${nameOf(dataset)} are kept for ${daysText(stored.days_in_effect)}.`}
          </Alert>
        )}
        {!limited && stored.retention_days !== null && (
          <Alert severity="info">Once saved, no more {nameOf(dataset)} expire. What was deleted can&apos;t be restored.</Alert>
        )}
        {warnings.length > 0 && (
          <div>
            <Typography variant="body2" color="text.secondary">
              With this period:
            </Typography>
            <ul style={{ margin: 0 }}>
              {warnings.map((w) => (
                <Typography key={w.consumer} component="li" variant="body2" color="text.secondary">
                  {w.message}
                </Typography>
              ))}
            </ul>
          </div>
        )}
        <PrimaryButton onClick={submit} disabled={busy || !dirty || !valid}>
          Save
        </PrimaryButton>
        {stored.updated_at && (
          <Typography variant="body2" color="text.secondary">
            Last changed {utcTime(stored.updated_at)}
            {stored.updated_by_name && ` by ${stored.updated_by_name}`}
          </Typography>
        )}
        {stored.last_runs.map((run) => (
          <LastRun key={run.id} run={run} again={goesOn(stored, run)} />
        ))}
      </Stack>
      {preview && (
        <ConfirmRetentionDialog
          stored={stored}
          preview={preview}
          purge={purge}
          busy={busy}
          onConfirm={() => save(true)}
          onCancel={() => setPreview(null)}
        />
      )}
    </Section>
  );
};

export default DatasetSection;
