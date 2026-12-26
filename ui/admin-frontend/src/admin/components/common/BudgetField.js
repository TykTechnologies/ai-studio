import React from "react";
import {
  Box,
  FormControl,
  FormHelperText,
  InputAdornment,
  InputLabel,
  MenuItem,
  Select,
  TextField,
} from "@mui/material";
import { PERIOD_OPTIONS } from "../../utils/budgetFormatter";

// BudgetField edits a budget where "not set" and 0 are different things:
// null is the empty choice (no limit, or on a new App the default that
// applies), and a number is a limit. 0 is a real limit: nothing may be spent
// and requests are refused. With alertOnly the limit refuses nothing: reaching
// it only sends alerts, and 0 sends none.
//
// With onPeriodChange it also edits the budget's period (budget_period:
// "monthly", "weekly" or "daily"). "" is unset: it shows as Monthly, or as
// periodEmptyLabel when that is given (a new App, whose unset period is its
// team's).
const BudgetField = ({
  label = "Budget",
  value,
  onChange,
  period = "",
  onPeriodChange,
  periodEmptyLabel,
  disabled = false,
  emptyLabel = "No limit",
  emptyHelp = "Spending is not capped.",
  alertOnly = false,
  testIdPrefix = "budget",
}) => {
  const hasLimit = value !== null && value !== undefined;
  const mode = hasLimit ? "amount" : "empty";

  const setMode = (next) => {
    if (next === "empty") onChange(null);
    else if (!hasLimit) onChange(0);
  };

  const setAmount = (raw) => {
    const n = raw === "" ? 0 : parseFloat(raw);
    onChange(Number.isNaN(n) ? 0 : Math.max(0, n));
  };

  let help = emptyHelp;
  if (hasLimit && alertOnly) {
    help = Number(value) === 0
      ? "A budget of 0 with alerts only: no requests are refused, and no alerts are sent."
      : "Alerts only: requests are not refused once this much has been spent in the period.";
  } else if (hasLimit) {
    help = Number(value) === 0
      ? "A budget of 0: nothing may be spent, and requests are refused."
      : "Requests are refused once this much has been spent in the period.";
  }

  return (
    <Box sx={{ display: "flex", gap: 2, alignItems: "flex-start" }}>
      <FormControl sx={{ minWidth: 180 }} disabled={disabled}>
        <InputLabel id={`${testIdPrefix}-mode-label`}>{label}</InputLabel>
        <Select
          labelId={`${testIdPrefix}-mode-label`}
          label={label}
          value={mode}
          onChange={(e) => setMode(e.target.value)}
          inputProps={{ "data-testid": `${testIdPrefix}-mode` }}
        >
          <MenuItem value="empty">{emptyLabel}</MenuItem>
          <MenuItem value="amount">Fixed amount</MenuItem>
        </Select>
        <FormHelperText data-testid={`${testIdPrefix}-help`}>{help}</FormHelperText>
      </FormControl>
      {hasLimit && onPeriodChange && (
        <FormControl sx={{ minWidth: 140 }} disabled={disabled}>
          <InputLabel id={`${testIdPrefix}-period-label`}>Period</InputLabel>
          <Select
            labelId={`${testIdPrefix}-period-label`}
            label="Period"
            value={period || (periodEmptyLabel ? "" : "monthly")}
            onChange={(e) => onPeriodChange(e.target.value)}
            displayEmpty={Boolean(periodEmptyLabel)}
            inputProps={{ "data-testid": `${testIdPrefix}-period` }}
          >
            {periodEmptyLabel && <MenuItem value="">{periodEmptyLabel}</MenuItem>}
            {PERIOD_OPTIONS.map((o) => (
              <MenuItem key={o.value} value={o.value}>{o.label}</MenuItem>
            ))}
          </Select>
        </FormControl>
      )}
      {hasLimit && (
        <TextField
          label="Amount"
          type="number"
          value={value}
          onChange={(e) => setAmount(e.target.value)}
          disabled={disabled}
          inputProps={{ step: "0.01", min: "0", "data-testid": `${testIdPrefix}-amount` }}
          InputProps={{ startAdornment: <InputAdornment position="start">$</InputAdornment> }}
          sx={{ flex: 1 }}
        />
      )}
    </Box>
  );
};

export default BudgetField;
