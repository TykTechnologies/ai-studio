import React, { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, InputAdornment, MenuItem, Stack, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";
import BudgetDowngrade, { ACTION_BLOCK, ACTION_DOWNGRADE, exhaustionDraft, parseExhaustion, sameExhaustion } from "./BudgetDowngrade";

// The spend caps per coding session (TAS-115, Enterprise) of a project or an
// agent type: one for every session, and one for autonomous ones.

const AUTONOMOUS = "autonomous";
const CLASSES = ["", AUTONOMOUS];

const AMOUNT_ERROR = "Enter an amount above 0, or nothing.";
const isEmpty = ({ text }) => text.trim() === "";
const isInvalid = ({ text }) => text.trim() !== "" && !(Number(text) > 0 && Number.isFinite(Number(text)));

/** What the fields show for each class: { text, exhaustion }. */
const draftsOf = (view) =>
  Object.fromEntries(
    CLASSES.map((c) => {
      const cap = view?.caps?.find(({ autonomy_class: of = "" }) => of === c);
      return [c, { text: cap ? String(cap.amount) : "", exhaustion: exhaustionDraft(cap?.on_exhaustion) }];
    })
  );
const errorOf = (draft) => {
  if (isEmpty(draft)) return "";
  return isInvalid(draft) ? AMOUNT_ERROR : parseExhaustion(draft.exhaustion).error;
};
const isChanged = (draft, stored) =>
  isInvalid(draft) || Number(draft.text) !== Number(stored.text) || (!isEmpty(draft) && !sameExhaustion(draft.exhaustion, stored.exhaustion));
const capOf = (c, { text, exhaustion }) => {
  const { value } = parseExhaustion(exhaustion);
  return {
    amount: Number(text),
    ...(c && { autonomy_class: c }),
    ...(value.action !== ACTION_BLOCK && { on_exhaustion: value }),
  };
};

/**
 * The caps of the object at path ("/projects/3"), by autonomy class, kept apart from
 * the form around them. available is false until it is loaded, and stays false where the server
 * has none for this caller. save() answers an error text, or null.
 */
export const useSessionCaps = (path) => {
  const [view, setView] = useState(null);
  const [drafts, setDrafts] = useState(() => draftsOf(null));
  const url = path && `${path}/session-caps`;
  const show = useCallback((data) => {
    setView(data);
    setDrafts(draftsOf(data));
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
    const stored = draftsOf(view);
    const error = CLASSES.map((c) => errorOf(drafts[c])).find(Boolean) || "";
    const invalid = error !== "";
    const dirty = view !== null && CLASSES.some((c) => isChanged(drafts[c], stored[c]));
    return {
      available: view !== null,
      view,
      drafts,
      change: (c, fields) => setDrafts((all) => ({ ...all, [c]: { ...all[c], ...fields } })),
      invalid,
      dirty,
      save: async () => {
        if (!dirty) return null;
        if (invalid) return error;
        try {
          const r = await apiClient.put(url, {
            caps: [
              ...CLASSES.filter((c) => !isEmpty(drafts[c])).map((c) => capOf(c, drafts[c])),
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
  }, [view, drafts, url, show]);
};

const olderEdgesText = ({ some_edges_without_session_caps: some, edges_without_session_caps: edges = [] }) => {
  if (some === null || some === undefined) return "Could not check whether every connected Microgateway enforces these caps.";
  if (edges.length === 0) {
    return "Some connected Microgateways do not enforce all of these caps: they are too old, or Community Edition builds. Ask an administrator to upgrade them.";
  }
  return `These Microgateways do not enforce all of these caps, because they are too old or Community Edition builds: ${edges.map((e) => e.edge_id).join(", ")}.`;
};

const CapFields = ({ caps, of, label, help, disabled, testId }) => {
  const draft = caps.drafts[of];
  const { exhaustion } = draft;
  const setExhaustion = (next) => caps.change(of, { exhaustion: next });
  const invalid = isInvalid(draft);
  return (
    <Stack spacing={2}>
      <TextField
        fullWidth
        size="small"
        label={label}
        value={draft.text}
        onChange={(e) => caps.change(of, { text: e.target.value })}
        disabled={disabled}
        error={invalid}
        helperText={invalid ? AMOUNT_ERROR : help}
        InputProps={{ startAdornment: <InputAdornment position="start">$</InputAdornment> }}
        inputProps={{ inputMode: "decimal" }}
      />
      {!isEmpty(draft) && (
        <TextField
          select
          fullWidth
          size="small"
          label={of === AUTONOMOUS ? "When an autonomous session has spent its cap" : "When a session has spent the cap"}
          value={exhaustion.action}
          onChange={(e) => setExhaustion({ ...exhaustion, action: e.target.value })}
          disabled={disabled}
          inputProps={{ "data-testid": `${testId}-action` }}
        >
          <MenuItem value={ACTION_BLOCK}>Refuse requests</MenuItem>
          <MenuItem value={ACTION_DOWNGRADE}>Switch to a cheaper model</MenuItem>
        </TextField>
      )}
      {!isEmpty(draft) && exhaustion.action === ACTION_DOWNGRADE && (
        <BudgetDowngrade
          draft={exhaustion}
          onChange={setExhaustion}
          disabled={disabled}
          testId={testId}
          of="cap"
          someOlderEdges={caps.view.some_edges_without_budget_downgrade === true}
          olderEdges={caps.view.edges_without_budget_downgrade}
        />
      )}
    </Stack>
  );
};

/** The fields for useSessionCaps; nothing where there are no caps to show. */
const SessionCaps = ({ caps, disabled = false }) => {
  if (!caps.available) return null;
  return (
    <Stack spacing={2} data-testid="session-caps">
      {caps.view.caps.length > 0 && caps.view.some_edges_without_session_caps !== false && (
        <Alert severity="warning" data-testid="session-caps-older-edges">
          {olderEdgesText(caps.view)}
        </Alert>
      )}
      <CapFields
        caps={caps}
        of=""
        label="Spend cap per coding session"
        disabled={disabled}
        testId="session-caps"
        help="Protection against runaway sessions: once one session has spent this much, its next request is refused or goes to a cheaper model. The sessions it starts count towards it, and are treated like it. Empty means no cap."
      />
      <CapFields
        caps={caps}
        of={AUTONOMOUS}
        label="Spend cap per autonomous session"
        disabled={disabled}
        testId="session-caps-autonomous"
        help="For sessions that the agent says run without a person, such as claude -p and codex exec. The cap for every session applies to them too, so this one can only be stricter. The agent says so itself: for CI that needs a limit it can't get around, use a separate App or agent identity with a budget."
      />
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p">
        If several caps apply to a session, such as those of the project and the agent type, each acts on its own when it is reached. A
        cap that switches the model does so until a cap that refuses is reached; from then on requests are refused, whichever cap is
        lower. If both are reached at the same amount, requests are refused.
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p">
        Microgateways enforce the caps, each with its own count; Studio&apos;s own gateway does not. They are not budgets: a new
        session starts a new count, and requests without a session or a verified user are not capped.
      </Typography>
    </Stack>
  );
};

export default SessionCaps;
