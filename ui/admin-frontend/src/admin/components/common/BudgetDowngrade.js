import React from "react";
import { Alert, InputAdornment, Stack, TextField } from "@mui/material";

// What happens once a budget or session cap is used up (TAS-115): requests are
// refused, or go on with a cheaper model up to a hard limit.

export const ACTION_BLOCK = "block";
export const ACTION_DOWNGRADE = "downgrade";

/** The server's on_exhaustion (none: refuse) as the state of the fields. */
export const exhaustionDraft = (on) => ({
  action: on?.action === ACTION_DOWNGRADE ? ACTION_DOWNGRADE : ACTION_BLOCK,
  model: on?.model || "",
  hardLimit: on?.hard_limit ? String(on.hard_limit) : "",
});

/** The draft as { value, error }: value is what the server takes. */
export const parseExhaustion = ({ action, model, hardLimit }) => {
  if (action !== ACTION_DOWNGRADE) return { value: { action: ACTION_BLOCK }, error: "" };
  const limit = Number(hardLimit);
  if (!model.trim()) return { value: null, error: "Enter the cheaper model." };
  if (!(limit > 0 && Number.isFinite(limit))) return { value: null, error: "Enter a hard limit above the budget." };
  return { value: { action, model: model.trim(), hard_limit: limit }, error: "" };
};

/** Whether two drafts ask the server for the same. */
export const sameExhaustion = (a, b) =>
  a.action === b.action && (a.action !== ACTION_DOWNGRADE || (a.model.trim() === b.model.trim() && Number(a.hardLimit) === Number(b.hardLimit)));

export const noDowngradeText = (edges) =>
  `${
    edges.length ? `These Microgateways cannot switch models: ${edges.map((e) => e.edge_id).join(", ")}.` : "Some connected Microgateways cannot switch models."
  } A Community Edition build enforces no budgets or caps: requests go on with the model they ask for, also past the hard limit. An older Enterprise build refuses requests for the budgets it knows. It does not enforce budgets per user or agent type, or session caps, and before 2.3 not those of model providers.`;

/** The fields of a downgrade. of is what is used up: "budget" or "cap". */
const BudgetDowngrade = ({ draft, onChange, disabled, testId, of = "budget", someOlderEdges, olderEdges = [] }) => (
  <Stack spacing={2}>
    <TextField
      fullWidth
      size="small"
      label="Cheaper model"
      value={draft.model}
      onChange={(e) => onChange({ ...draft, model: e.target.value })}
      disabled={disabled}
      helperText="The model of the same LLM provider that requests go on with. It must be allowed there and have prices above 0 for output and input tokens; otherwise requests are refused. For a free model, set a very small price, for example 0.01 per million tokens. A request keeps its own model if that is cheaper: its output price is lower, or the same with a lower input price. A model without both prices is always switched. Requests that do not generate text are refused. Choose a model of the same generation: with an older one, coding sessions may stop as if the budget were blocked. Plugins that run before or at sign-in see the requested model, not this one."
      inputProps={{ "data-testid": `${testId}-model` }}
    />
    <TextField
      fullWidth
      size="small"
      label="Hard limit"
      value={draft.hardLimit}
      onChange={(e) => onChange({ ...draft, hardLimit: e.target.value })}
      disabled={disabled}
      helperText={`All requests are refused once this much is spent. It must be higher than the ${of}.`}
      InputProps={{ startAdornment: <InputAdornment position="start">$</InputAdornment> }}
      inputProps={{ "data-testid": `${testId}-hard-limit`, inputMode: "decimal" }}
    />
    {someOlderEdges && (
      <Alert severity="warning" data-testid={`${testId}-no-downgrade-edges`}>
        {noDowngradeText(olderEdges)}
      </Alert>
    )}
  </Stack>
);

export default BudgetDowngrade;
