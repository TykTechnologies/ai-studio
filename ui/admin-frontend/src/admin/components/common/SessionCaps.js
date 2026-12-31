import React, { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, InputAdornment, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";

// The spend caps per coding session (TAS-115, Enterprise) of a project or an
// agent type: one for every session, and one for autonomous ones.

const AUTONOMOUS = "autonomous";
const CLASSES = ["", AUTONOMOUS];

const textsOf = (view) =>
  Object.fromEntries(
    CLASSES.map((c) => {
      const cap = view?.caps?.find(({ autonomy_class: of = "" }) => of === c);
      return [c, cap ? String(cap.amount) : ""];
    })
  );
const isInvalid = (text) => text.trim() !== "" && !(Number(text) > 0 && Number.isFinite(Number(text)));

/**
 * The caps of the object at path ("/projects/3"), by autonomy class, kept apart from
 * the form around them. available is false until it is loaded, and stays false where the server
 * has none for this caller. save() answers an error text, or null.
 */
export const useSessionCaps = (path) => {
  const [view, setView] = useState(null);
  const [texts, setTexts] = useState(() => textsOf(null));
  const url = path && `${path}/session-caps`;
  const show = useCallback((data) => {
    setView(data);
    setTexts(textsOf(data));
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
    const stored = textsOf(view);
    const invalid = CLASSES.some((c) => isInvalid(texts[c]));
    const dirty = view !== null && (invalid || CLASSES.some((c) => Number(texts[c]) !== Number(stored[c])));
    return {
      available: view !== null,
      view,
      texts,
      setText: (c, text) => setTexts((all) => ({ ...all, [c]: text })),
      invalid,
      dirty,
      save: async () => {
        if (!dirty) return null;
        if (invalid) return "Enter an amount above 0, or nothing.";
        try {
          const r = await apiClient.put(url, {
            caps: [
              ...CLASSES.filter((c) => texts[c].trim() !== "").map((c) => ({
                amount: Number(texts[c]),
                ...(c && { autonomy_class: c }),
              })),
              // Saving replaces every cap, so those that have no field here go back as they are.
              ...view.caps.filter(({ autonomy_class: of = "" }) => !CLASSES.includes(of)),
            ],
          });
          show(r.data.data);
          return null;
        } catch (err) {
          return err?.response?.data?.errors?.[0]?.detail || err?.message || "the server refused it";
        }
      },
    };
  }, [view, texts, url, show]);
};

const olderEdgesText = ({ some_edges_without_session_caps: some, edges_without_session_caps: edges = [] }) => {
  if (some === null || some === undefined) return "Could not check whether every connected Microgateway enforces these caps.";
  if (edges.length === 0) {
    return "Some connected Microgateways do not enforce all of these caps: they are too old, or Community Edition builds. Ask an administrator to upgrade them.";
  }
  return `These Microgateways do not enforce all of these caps, because they are too old or Community Edition builds: ${edges.map((e) => e.edge_id).join(", ")}.`;
};

const CapField = ({ caps, of, label, help, disabled, sx }) => {
  const invalid = isInvalid(caps.texts[of]);
  return (
    <TextField
      fullWidth
      size="small"
      label={label}
      value={caps.texts[of]}
      onChange={(e) => caps.setText(of, e.target.value)}
      disabled={disabled}
      error={invalid}
      helperText={invalid ? "Enter an amount above 0, or nothing." : help}
      InputProps={{ startAdornment: <InputAdornment position="start">$</InputAdornment> }}
      inputProps={{ inputMode: "decimal" }}
      sx={sx}
    />
  );
};

/** The fields for useSessionCaps; nothing where there are no caps to show. */
const SessionCaps = ({ caps, disabled = false }) => {
  if (!caps.available) return null;
  return (
    <div data-testid="session-caps">
      {caps.view.caps.length > 0 && caps.view.some_edges_without_session_caps !== false && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="session-caps-older-edges">
          {olderEdgesText(caps.view)}
        </Alert>
      )}
      <CapField
        caps={caps}
        of=""
        label="Spend cap per coding session"
        disabled={disabled}
        help="Protection against runaway sessions: once one session has spent this much, its next request is refused. The sessions it starts count towards it, and are refused with it. Empty means no cap. If the project and the agent type both have one, the lower one applies."
      />
      <CapField
        caps={caps}
        of={AUTONOMOUS}
        label="Spend cap per autonomous session"
        disabled={disabled}
        sx={{ mt: 2 }}
        help="For sessions that the agent says run without a person, such as claude -p and codex exec. The lower one of the two caps applies to them, so this one can only be stricter. The agent says so itself: for CI that needs a limit it can't get around, use a separate App or agent identity with a budget."
      />
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mt: 1 }}>
        Microgateways enforce the caps, each with its own count; Studio&apos;s own gateway does not. They are not budgets: a new
        session starts a new count, and requests without a session or a verified user are not capped.
      </Typography>
    </div>
  );
};

export default SessionCaps;
