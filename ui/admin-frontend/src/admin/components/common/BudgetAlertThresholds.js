import React, { useCallback, useEffect, useMemo, useState } from "react";
import { TextField } from "@mui/material";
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

/**
 * The alert thresholds of one budget, kept apart from the form around it:
 * path is the budget's object ("/apps/3"), empty while there is none, and url
 * its settings where they are not below it. applied
 * is false until they are loaded, and stays false where the server does not
 * use them; the field is then not shown. save() answers an error text, or null.
 */
export const useBudgetAlerts = (path, url = path && `${path}/budget-settings`) => {
  const [settings, setSettings] = useState(null);
  const [text, setText] = useState("");
  const show = useCallback((data) => {
    setSettings(data);
    setText((data?.alert_thresholds || []).join(", "));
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
    const dirty = applied && (error !== "" || thresholds.join() !== stored.join());
    return {
      applied,
      text,
      setText,
      error,
      dirty,
      defaults,
      stored: applied && stored.length ? stored : defaults,
      reset: () => show(settings),
      save: async () => {
        if (!dirty) return null;
        if (error) return error;
        try {
          const r = await apiClient.patch(url, { alert_thresholds: thresholds });
          show(r.data.data);
          return null;
        } catch (err) {
          return err?.response?.data?.errors?.[0]?.detail || err?.message || "the server refused them";
        }
      },
    };
  }, [settings, text, url, show]);
};

/** The field for useBudgetAlerts; nothing where the server does not use thresholds. */
const BudgetAlertThresholds = ({ alerts, disabled = false, testId = "budget-alert-thresholds" }) => {
  if (!alerts.applied) return null;
  const { thresholds } = parseThresholds(alerts.text);
  let help = `Percentages of the budget, separated by commas. Empty means the default: ${formatThresholds(alerts.defaults)}.`;
  if (thresholds?.length && !thresholds.includes(100)) help += " Without 100, no alert says that the budget is used up.";
  return (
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
  );
};

export default BudgetAlertThresholds;
