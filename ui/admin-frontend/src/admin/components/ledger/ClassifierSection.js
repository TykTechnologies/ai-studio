import React from "react";
import { Alert, MenuItem, Stack, TextField, Typography } from "@mui/material";
import Section from "../common/Section";
import { formatMoney } from "../coding-agents/format";

const count = (n) => n.toLocaleString();
const blocks = (n) => `${count(n)} ${n === 1 ? "block" : "blocks"}`;

/** The share that a percentage as typed stands for, or null. */
export const sampleOf = (percent) => {
  const n = Number(percent);
  return percent.trim() !== "" && n > 0 && n <= 100 ? n / 100 : null;
};

/** What the chosen LLM would cost, from what the ledger recorded. */
export const estimateText = (report, llm, sample) => {
  const last = `the last ${report.days} days`;
  if (!report.recorded_blocks) return `No estimate: the context ledger recorded nothing in ${last}.`;
  const asked = Math.ceil(llm.blocks * sample);
  if (!asked) {
    return `The context ledger recorded nothing in ${last} that this model would be asked about, with the saved taxonomy version.`;
  }
  const basis = `${blocks(asked)} from ${last} that it would be asked about, with the saved taxonomy version`;
  const calls = report.classifier_calls;
  const twice = calls
    ? ` That counts the ${count(calls)} ${calls === 1 ? "call" : "calls"} to classifiers in that time, so some content can be in it twice.`
    : "";
  if (llm.cost === null) return `No estimate: ${llm.model} has no model price. There were at most ${basis}.${twice}`;
  return (
    `Estimate: at most about ${formatMoney(llm.cost * sample, llm.currency)} for ${report.days} days. ` +
    `It is the input price of ${llm.model} for ${basis}. Gateways remember answers, so it can be less.${twice}`
  );
};

const usageText = (report) => {
  if (report.usage.length === 0) return "It was not called.";
  const calls = report.usage.reduce((sum, u) => sum + u.calls, 0);
  const cost = report.usage.map((u) => formatMoney(u.cost, u.currency)).join(" + ");
  return `${count(calls)} ${calls === 1 ? "call" : "calls"}, estimated cost ${cost}.`;
};

/**
 * The decision model that the context ledger asks about content the rules leave
 * open (TAS-104). report is the answer of GET /ledger-classifier, null while it
 * loads; percent is the sample as typed.
 */
const ClassifierSection = ({ report, error, llmId, storedLLMId, onLLM, percent, onPercent, disabled }) => {
  const llms = report?.llms || [];
  const chosen = llms.find((l) => l.id === llmId);
  const sample = sampleOf(percent);
  const unscored = report?.unscored_llms || [];

  return (
    <Section
      title="Classifier model"
      description="A decision model that chooses the category of content the rules leave open. Without one, that content stays unclassified, and added categories stay empty."
      sx={{ mt: 3 }}
    >
      <Stack spacing={2} alignItems="flex-start">
        {error && <Alert severity="error">{error}</Alert>}
        <TextField
          select
          label="Model provider"
          value={llmId}
          disabled={disabled}
          onChange={(e) => onLLM(e.target.value)}
          helperText="Active providers without a namespace whose default model is a decision model."
          sx={{ width: 480, maxWidth: "100%" }}
        >
          <MenuItem value={0}>None</MenuItem>
          {llms.map((l) => (
            <MenuItem key={l.id} value={l.id}>
              {l.name} ({l.model}), privacy score {l.privacy_score}
            </MenuItem>
          ))}
          {llmId !== 0 && !chosen && (
            <MenuItem value={llmId}>{report ? `Provider ${llmId}, which cannot be used now` : `Provider ${llmId}`}</MenuItem>
          )}
        </TextField>
        {llmId !== 0 && (
          <>
            <TextField
              type="number"
              label="Sample (%)"
              value={percent}
              disabled={disabled}
              onChange={(e) => onPercent(e.target.value)}
              error={sample === null}
              helperText={
                sample === null
                  ? "Enter a number above 0, up to 100."
                  : "The share of the content that the model is asked about. The same content is always in it or always out."
              }
              slotProps={{ htmlInput: { min: 0, max: 100, step: "any" } }}
              sx={{ width: 480, maxWidth: "100%" }}
            />
            <Alert severity="warning">
              Text from the calls of coding agents, including what developers write, is sent to this provider. It gets
              content only from calls to model providers whose privacy score is not higher than its own.
            </Alert>
            {unscored.length > 0 && (
              <Alert severity="warning">
                These model providers have the privacy score 0, which is also the score of one that was never given any, so
                their content may go to any classifier: {unscored.join(", ")}.
              </Alert>
            )}
            {chosen && sample !== null && (
              <Typography variant="body2" data-testid="classifier-estimate">
                {estimateText(report, chosen, sample)}
              </Typography>
            )}
            <Typography variant="body2" color="text.secondary">
              With a sample below 100%, or when the model is too busy or not available, added categories show less than there
              was: the rest stays in the category they are part of.
            </Typography>
          </>
        )}
        {report && storedLLMId !== 0 && llmId === storedLLMId && (
          <Typography variant="body2" component="div" data-testid="classifier-usage">
            <strong>Last {report.days} days</strong>
            <div>{usageText(report)}</div>
            <div>
              Unclassified as the model was busy, not available or sampling: {blocks(report.not_attempted_blocks)}. As its
              privacy score is too low: {blocks(report.privacy_blocks)}.
            </div>
            <div>
              Content that stayed in a rule&apos;s category is not in these numbers. The gateways&apos; metric{" "}
              <code>aistudio_ledger_classifier_blocks_total</code> counts it.
            </div>
          </Typography>
        )}
      </Stack>
    </Section>
  );
};

export default ClassifierSection;
