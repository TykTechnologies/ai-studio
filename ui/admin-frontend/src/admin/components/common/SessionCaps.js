import React, { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, InputAdornment, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";

// The spend cap per coding session (TAS-115, Enterprise) of a project or an
// agent type.

const textOf = (view) => (view?.caps?.length ? String(view.caps[0].amount) : "");

/**
 * The cap of the object at path ("/projects/3"), kept apart from the form around
 * it. available is false until it is loaded, and stays false where the server
 * has none for this caller. save() answers an error text, or null.
 */
export const useSessionCaps = (path) => {
  const [view, setView] = useState(null);
  const [text, setText] = useState("");
  const url = path && `${path}/session-caps`;
  const show = useCallback((data) => {
    setView(data);
    setText(textOf(data));
  }, []);

  useEffect(() => {
    show(null);
    if (!url) return undefined;
    let live = true;
    Promise.resolve(apiClient.get(url))
      .then((r) => live && show(Array.isArray(r?.data?.data?.caps) ? r.data.data : null))
      .catch(() => {}); // not licensed or not readable: not shown
    return () => {
      live = false;
    };
  }, [url, show]);

  return useMemo(() => {
    const value = text.trim();
    const amount = Number(value);
    const invalid = value !== "" && !(amount > 0 && Number.isFinite(amount));
    const dirty = view !== null && (invalid || amount !== Number(textOf(view)));
    return {
      available: view !== null,
      view,
      text,
      setText,
      invalid,
      dirty,
      save: async () => {
        if (!dirty) return null;
        if (invalid) return "Enter an amount above 0, or nothing.";
        try {
          const r = await apiClient.put(url, { caps: value === "" ? [] : [{ amount }] });
          show(r.data.data);
          return null;
        } catch (err) {
          return err?.response?.data?.errors?.[0]?.detail || err?.message || "the server refused it";
        }
      },
    };
  }, [view, text, url, show]);
};

const olderEdgesText = ({ some_edges_without_session_caps: some, edges_without_session_caps: edges = [] }) => {
  if (some === null || some === undefined) return "Could not check whether every connected Microgateway enforces session caps.";
  if (edges.length === 0) {
    return "Some connected Microgateways do not enforce session caps: they are too old, or Community Edition builds. Ask an administrator to upgrade them.";
  }
  return `These Microgateways do not enforce session caps, because they are too old or Community Edition builds: ${edges.map((e) => e.edge_id).join(", ")}.`;
};

/** The field for useSessionCaps; nothing where there is no cap to show. */
const SessionCaps = ({ caps, disabled = false }) => {
  if (!caps.available) return null;
  return (
    <div data-testid="session-caps">
      {caps.view.caps.length > 0 && caps.view.some_edges_without_session_caps !== false && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="session-caps-older-edges">
          {olderEdgesText(caps.view)}
        </Alert>
      )}
      <TextField
        fullWidth
        size="small"
        label="Spend cap per coding session"
        value={caps.text}
        onChange={(e) => caps.setText(e.target.value)}
        disabled={disabled}
        error={caps.invalid}
        helperText={
          caps.invalid
            ? "Enter an amount above 0, or nothing."
            : "Protection against runaway sessions: once one session has spent this much, its next request is refused. The sessions it starts count towards it, and are refused with it. Empty means no cap. If the project and the agent type both have one, the lower one applies."
        }
        InputProps={{ startAdornment: <InputAdornment position="start">$</InputAdornment> }}
        inputProps={{ inputMode: "decimal" }}
      />
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mt: 1 }}>
        Microgateways enforce the cap, each with its own count; Studio&apos;s own gateway does not. It is not a budget: a new
        session starts a new count, and requests without a session or a verified user are not capped.
      </Typography>
    </div>
  );
};

export default SessionCaps;
