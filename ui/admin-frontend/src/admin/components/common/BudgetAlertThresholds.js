import React, { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, MenuItem, Stack, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";

const MAX_THRESHOLDS = 10;
export const DEFAULT_THRESHOLDS = [80, 100];

/** "50, 90" as { thresholds, error }; empty is [] (the default). The rules are the server's. */
export const parseThresholds = (text) => {
  const parts = text.split(",").map((s) => s.trim().replace(/\s*%$/, ""));
  if (parts.every((s) => s === "")) return { thresholds: [], error: "" };
  const refuse = (error) => ({ thresholds: null, error });
  const thresholds = parts.map((s) => (/^\d+$/.test(s) ? Number(s) : NaN));
  if (thresholds.some((n) => !(n >= 1 && n <= 100))) return refuse("Enter whole percentages from 1 to 100, separated by commas.");
  if (new Set(thresholds).size !== thresholds.length) return refuse("Enter each percentage once.");
  if (thresholds.length > MAX_THRESHOLDS) return refuse(`Enter at most ${MAX_THRESHOLDS} percentages.`);
  return { thresholds: thresholds.sort((a, b) => a - b), error: "" };
};

/** [50, 80, 100] as "50%, 80% and 100%". */
export const formatThresholds = (thresholds) => {
  const all = thresholds.map((n) => `${n}%`);
  return all.length < 2 ? all.join("") : `${all.slice(0, -1).join(", ")} and ${all[all.length - 1]}`;
};

export const MODE_ENFORCE = "enforce";
export const MODE_LOG_ONLY = "log_only";

/**
 * What Microgateways that predate log-only budgets do. pushed: the budget is
 * also in their configuration, from which they take a change of mode.
 */
export const olderEdgesText = (edges, pushed) => {
  const which = edges.length
    ? `These Microgateways are too old for log-only budgets: ${edges.map((e) => e.edge_id).join(", ")}.`
    : "Some connected Microgateways are too old for log-only budgets.";
  const change = pushed
    ? " They may apply a change of mode only when you push the configuration to them: until then they can still refuse requests after a switch to log-only, and not enforce the budget after a switch back."
    : "";
  return `${which} In log-only mode they let requests through without counting them.${change}`;
};

const hitsText = (hits) =>
  hits?.count
    ? `${hits.count.toLocaleString()} ${hits.count === 1 ? "request" : "requests"} would have been refused since ${new Date(hits.period_start).toLocaleDateString()}.`
    : "No request would have been refused in this budget period.";

/**
 * The settings of one budget (alert thresholds and mode), kept apart from the form around it:
 * path is the budget's object ("/apps/3"), empty while there is none, and url
 * its settings where they are not below it. applied
 * is false until they are loaded, and stays false where the server does not
 * use them; the fields are then not shown. save() sends what changed and answers an error text, or null.
 */
export const useBudgetAlerts = (path, url = path && `${path}/budget-settings`) => {
  const [settings, setSettings] = useState(null);
  const [text, setText] = useState("");
  const [mode, setMode] = useState(MODE_ENFORCE);
  const show = useCallback((data) => {
    setSettings(data);
    setText((data?.alert_thresholds || []).join(", "));
    setMode(data?.mode || MODE_ENFORCE);
  }, []);

  useEffect(() => {
    show(null);
    if (!url) return undefined;
    let live = true;
    Promise.resolve(apiClient.get(url))
      .then((r) => live && show(r?.data?.data ?? null))
      .catch(() => {}); // not licensed or not readable: not shown
    return () => {
      live = false;
    };
  }, [url, show]);

  return useMemo(() => {
    const applied = settings?.applied === true;
    const stored = settings?.alert_thresholds || [];
    const defaults = settings?.default_alert_thresholds || DEFAULT_THRESHOLDS;
    const { thresholds, error } = parseThresholds(text);
    const textDirty = applied && (error !== "" || thresholds.join() !== stored.join());
    const modeAvailable = settings?.mode_available === true;
    const modeDirty = applied && modeAvailable && mode !== (settings.mode || MODE_ENFORCE);
    const dirty = textDirty || modeDirty;
    return {
      applied,
      text,
      setText,
      error,
      dirty,
      mode,
      setMode,
      modeAvailable,
      modeDirty,
      hits: settings?.log_only_hits,
      someOlderEdges: settings?.some_edges_without_log_only_budgets === true,
      olderEdges: settings?.edges_without_log_only_budgets || [],
      defaults,
      stored: applied && stored.length ? stored : defaults,
      reset: () => show(settings),
      save: async () => {
        if (!dirty) return null;
        if (error) return error;
        try {
          const r = await apiClient.patch(url, {
            ...(textDirty && { alert_thresholds: thresholds }),
            ...(modeDirty && { mode }),
          });
          show(r.data.data);
          return null;
        } catch (err) {
          return err?.response?.data?.errors?.[0]?.detail || err?.message || "the server refused them";
        }
      },
    };
  }, [settings, text, mode, url, show]);
};

const BudgetMode = ({ alerts, disabled, pushed, testId }) => {
  const logOnly = alerts.mode === MODE_LOG_ONLY;
  return (
    <>
      <TextField
        select
        fullWidth
        label="When the budget is used up"
        value={alerts.mode}
        onChange={(e) => alerts.setMode(e.target.value)}
        disabled={disabled}
        inputProps={{ "data-testid": testId }}
        helperText={
          logOnly
            ? "Nothing is refused. Requests over the budget go on and are counted; the count can be up to an hour behind."
            : "Requests over the budget are refused."
        }
      >
        <MenuItem value={MODE_ENFORCE}>Refuse requests</MenuItem>
        <MenuItem value={MODE_LOG_ONLY}>Log only</MenuItem>
      </TextField>
      {logOnly && !alerts.modeDirty && (
        <Typography variant="body2" color="text.secondary" data-testid={`${testId}-hits`}>
          {hitsText(alerts.hits)}
        </Typography>
      )}
      {alerts.someOlderEdges && (logOnly || alerts.modeDirty) && (
        <Alert severity="warning" data-testid={`${testId}-older-edges`}>
          {olderEdgesText(alerts.olderEdges, pushed)}
        </Alert>
      )}
    </>
  );
};

/**
 * The fields for useBudgetAlerts; nothing where the server does not use the
 * settings. pushed is false for budgets that are not part of the
 * configuration of Microgateways.
 */
const BudgetAlertThresholds = ({ alerts, disabled = false, testId = "budget-alert-thresholds", pushed = true }) => {
  if (!alerts.applied) return null;
  const { thresholds } = parseThresholds(alerts.text);
  let help = `Percentages of the budget, separated by commas. Empty means the default: ${formatThresholds(alerts.defaults)}.`;
  if (thresholds?.length && !thresholds.includes(100)) help += " Without 100, no alert says that the budget is used up.";
  return (
    <Stack spacing={2}>
      <TextField
        fullWidth
        label="Send alerts at (%)"
        value={alerts.text}
        onChange={(e) => alerts.setText(e.target.value)}
        placeholder={alerts.defaults.join(", ")}
        InputLabelProps={{ shrink: true }}
        disabled={disabled}
        error={Boolean(alerts.error)}
        helperText={alerts.error || help}
        inputProps={{ "data-testid": testId }}
      />
      {alerts.modeAvailable && <BudgetMode alerts={alerts} disabled={disabled} pushed={pushed} testId={`${testId}-mode`} />}
    </Stack>
  );
};

export default BudgetAlertThresholds;
