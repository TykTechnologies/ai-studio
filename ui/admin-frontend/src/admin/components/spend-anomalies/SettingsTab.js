import React, { useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  FormControlLabel,
  MenuItem,
  Stack,
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import { spendAnomalyService } from "../../services/spendAnomalyService";
import Can from "../rbac/Can";
import { P } from "../../rbac/permissions";
import { formatAmount } from "./format";

// The Settings tab: detection on or off, the sensitivity, and the floor
// overrides per currency next to the floors in effect. A floor is the
// smallest excess worth an alert; by default it scales with the
// organization's spend, and an override fixes it.

export const SENSITIVITIES = [
  { value: "low", label: "Low", help: "Fewer alerts: only large deviations." },
  { value: "medium", label: "Medium", help: "The default." },
  { value: "high", label: "High", help: "More alerts: smaller deviations too." },
];

const CURRENCY = /^[A-Z]{3}$/;
const AMOUNT = /^\d+(\.\d+)?$/;

/** The form's override rows: every currency with floors or an override. */
export const overrideRows = (settings) => {
  const a = settings?.attributes || {};
  const currencies = new Set([...Object.keys(a.floors_in_effect || {}), ...Object.keys(a.floor_overrides || {})]);
  if (currencies.size === 0) currencies.add("USD");
  return [...currencies].sort().map((currency) => {
    const o = (a.floor_overrides || {})[currency] || {};
    const str = (v) => (typeof v === "number" ? String(v) : "");
    return { currency, hourly: str(o.hourly), daily: str(o.daily) };
  });
};

/** Field errors keyed "USD.hourly"; an override must be a number above 0. */
export const validateOverrides = (rows) => {
  const errors = {};
  rows.forEach((r) => {
    ["hourly", "daily"].forEach((k) => {
      const v = r[k].trim();
      if (v && (!AMOUNT.test(v) || Number(v) <= 0)) errors[`${r.currency}.${k}`] = "Enter an amount above 0, or leave it empty.";
    });
  });
  return errors;
};

/** The PUT body's floor_overrides: null clears an override. */
export const toFloorOverrides = (rows) =>
  Object.fromEntries(
    rows.map((r) => [
      r.currency,
      { hourly: r.hourly.trim() ? Number(r.hourly) : null, daily: r.daily.trim() ? Number(r.daily) : null },
    ]),
  );

const SettingsTab = ({ settings, onSaved }) => {
  const a = settings?.attributes || {};
  const [enabled, setEnabled] = useState(Boolean(a.enabled));
  const [sensitivity, setSensitivity] = useState(a.sensitivity || "medium");
  const [rows, setRows] = useState(() => overrideRows(settings));
  const [newCurrency, setNewCurrency] = useState("");
  const [errors, setErrors] = useState({});
  const [saving, setSaving] = useState(false);
  const [message, setMessage] = useState(null);

  useEffect(() => {
    setEnabled(Boolean(settings?.attributes?.enabled));
    setSensitivity(settings?.attributes?.sensitivity || "medium");
    setRows(overrideRows(settings));
  }, [settings]);

  const setRow = (currency, patch) => setRows((rs) => rs.map((r) => (r.currency === currency ? { ...r, ...patch } : r)));

  const addCurrency = () => {
    const c = newCurrency.trim().toUpperCase();
    if (!CURRENCY.test(c) || rows.some((r) => r.currency === c)) return;
    setRows((rs) => [...rs, { currency: c, hourly: "", daily: "" }].sort((x, y) => x.currency.localeCompare(y.currency)));
    setNewCurrency("");
  };

  const save = async () => {
    const found = validateOverrides(rows);
    setErrors(found);
    setMessage(null);
    if (Object.keys(found).length) return;
    setSaving(true);
    try {
      const saved = await spendAnomalyService.putSettings({ enabled, sensitivity, floor_overrides: toFloorOverrides(rows) });
      setMessage({ severity: "success", text: "Settings saved." });
      onSaved?.(saved);
    } catch (err) {
      setMessage({ severity: "error", text: err.response?.data?.errors?.[0]?.detail || "Could not save the settings." });
    } finally {
      setSaving(false);
    }
  };

  const floors = a.floors_in_effect || {};

  return (
    <Can permission={P.SPEND_ANOMALIES_WRITE}>
      {(canWrite) => (
        <Box sx={{ maxWidth: 820 }}>
          {message && (
            <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
              {message.text}
            </Alert>
          )}
          <FormControlLabel
            control={<Switch checked={enabled} onChange={(e) => setEnabled(e.target.checked)} disabled={!canWrite} />}
            label="Detect spend anomalies"
          />
          <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
            Spend history keeps being collected while detection is off. Switching it back on starts at the latest window,
            with no alerts for the time it was off.
          </Typography>

          <TextField
            select
            label="Sensitivity"
            value={sensitivity}
            onChange={(e) => setSensitivity(e.target.value)}
            disabled={!canWrite}
            helperText={SENSITIVITIES.find((s) => s.value === sensitivity)?.help || " "}
            sx={{ minWidth: 240, mb: 3 }}
          >
            {SENSITIVITIES.map((s) => (
              <MenuItem key={s.value} value={s.value}>
                {s.label}
              </MenuItem>
            ))}
          </TextField>

          <Typography variant="subtitle1" component="h3" sx={{ fontWeight: 600 }}>
            Alert floors
          </Typography>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
            The smallest excess over the expected spend that raises an anomaly. By default it scales with your
            organization's spend; an override fixes it. Leave an override empty to use the scaled floor.
          </Typography>
          <Table size="small" aria-label="Alert floors">
            <TableHead>
              <TableRow>
                <TableCell>Currency</TableCell>
                <TableCell>Hourly floor in effect</TableCell>
                <TableCell>Hourly override</TableCell>
                <TableCell>Daily floor in effect</TableCell>
                <TableCell>Daily override</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((r) => {
                const f = floors[r.currency];
                // source is per currency; whether a cell is overridden is per
                // granularity, from the saved overrides.
                const saved = (a.floor_overrides || {})[r.currency] || {};
                const inEffect = (g) =>
                  f ? `${formatAmount("cost", r.currency, f[g])}${saved[g] != null ? " (override)" : ""}` : "Not computed yet";
                return (
                  <TableRow key={r.currency}>
                    <TableCell>{r.currency}</TableCell>
                    <TableCell>{inEffect("hourly")}</TableCell>
                    <TableCell>
                      <TextField
                        size="small"
                        value={r.hourly}
                        onChange={(e) => setRow(r.currency, { hourly: e.target.value })}
                        disabled={!canWrite}
                        inputProps={{ inputMode: "decimal", "aria-label": `${r.currency} hourly override` }}
                        error={Boolean(errors[`${r.currency}.hourly`])}
                        helperText={errors[`${r.currency}.hourly`]}
                      />
                    </TableCell>
                    <TableCell>{inEffect("daily")}</TableCell>
                    <TableCell>
                      <TextField
                        size="small"
                        value={r.daily}
                        onChange={(e) => setRow(r.currency, { daily: e.target.value })}
                        disabled={!canWrite}
                        inputProps={{ inputMode: "decimal", "aria-label": `${r.currency} daily override` }}
                        error={Boolean(errors[`${r.currency}.daily`])}
                        helperText={errors[`${r.currency}.daily`]}
                      />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
          {canWrite && (
            <Stack direction="row" spacing={1} sx={{ mt: 2, alignItems: "center" }}>
              <TextField
                size="small"
                label="Add a currency"
                placeholder="EUR"
                value={newCurrency}
                onChange={(e) => setNewCurrency(e.target.value)}
                inputProps={{ maxLength: 3 }}
              />
              <Button onClick={addCurrency} disabled={!CURRENCY.test(newCurrency.trim().toUpperCase())}>
                Add
              </Button>
            </Stack>
          )}
          {canWrite && (
            <Box sx={{ mt: 3 }}>
              <Button variant="contained" onClick={save} disabled={saving}>
                Save settings
              </Button>
            </Box>
          )}
        </Box>
      )}
    </Can>
  );
};

export default SettingsTab;
