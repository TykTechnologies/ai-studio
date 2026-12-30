import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  FormControlLabel,
  MenuItem,
  Stack,
  Switch,
  TextField,
  Typography,
} from "@mui/material";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import SecretPicker, { SECRET_REF_PREFIX } from "../components/common/SecretPicker";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Built-in rate limiting (TAS-50): how the Microgateways of each namespace
// store their rate-limit counters. "" is the default row; a namespace
// without a row of its own uses it, and with neither an edge counts in
// memory. Full administrators only (api/nav.go, routes.js).

const emptyRow = (namespace) => ({ namespace, backend: "memory", redis_url: "", redis_password: "", fail_open: true, saved: false });

/**
 * The fieldsets the page shows: Default first, then every namespace that has
 * a row or an LLM, sorted; added holds namespaces the admin added here.
 */
export const namespaceRows = (settings = [], llmNamespaces = [], added = []) => {
  const byNs = new Map(settings.map((s) => [s.namespace, { ...s, saved: true }]));
  const names = new Set([...llmNamespaces, ...added, ...settings.map((s) => s.namespace)]);
  names.delete("");
  return [byNs.get("") || emptyRow(""), ...[...names].sort().map((ns) => byNs.get(ns) || emptyRow(ns))];
};

/**
 * The warning for a namespace LLMs use that has no settings of its own. It
 * also says why the namespace stays listed, for example after its settings
 * were deleted.
 */
export const fallbackWarning = (row, defaultRow, llmNamespaces) => {
  if (row.namespace === "" || row.saved || !llmNamespaces.includes(row.namespace)) return null;
  const listed = `LLMs use namespace "${row.namespace}", so it stays listed.`;
  return defaultRow?.saved && defaultRow.backend === "redis"
    ? `${listed} It has no settings of its own: its edges use the Default settings (shared Redis).`
    : `${listed} It has no settings of its own and the Default is not Redis: each edge in it counts in memory, so limits are per edge.`;
};

const validate = (row) => {
  const errors = {};
  if (row.backend !== "redis") return errors;
  if (!row.redis_url.trim()) errors.redis_url = "A Redis URL is required for the Redis backend";
  if (row.redis_password === SECRET_REF_PREFIX) errors.redis_password = "Choose a secret";
  return errors;
};

const SAVED_TEXT = "Saved. Edges get it on their next configuration push.";
const DELETED_TEXT = "Settings deleted. Edges get it on their next configuration push.";

/**
 * One namespace's settings. notice is a confirmation the page hands over
 * across a remount; removable rows (added here, not saved, no LLM uses
 * them) get a Remove that only discards them from the page.
 */
const NamespaceFieldset = ({ row, warning, notice, removable, onSaved, onDeleted, onRemove }) => {
  // The draft starts from row once: the page re-creates its rows on every
  // render, and the key below remounts the fieldset when the row is saved
  // or deleted.
  const [draft, setDraft] = useState(row);
  const [errors, setErrors] = useState({});
  // The fieldset is remounted after a save or delete (see the key below),
  // so the confirmation comes from the page.
  const [message, setMessage] = useState(notice ? { severity: "success", text: notice } : null);
  const [busy, setBusy] = useState(false);
  const pathNs = encodeURIComponent(row.namespace === "" ? "default" : row.namespace);
  const title = row.namespace === "" ? "Default" : `Namespace: ${row.namespace}`;

  const set = (field, value) => setDraft((d) => ({ ...d, [field]: value }));

  const save = async () => {
    const found = validate(draft);
    setErrors(found);
    if (Object.keys(found).length) return;
    setBusy(true);
    setMessage(null);
    try {
      const body = { backend: draft.backend, redis_url: draft.redis_url, fail_open: draft.fail_open };
      if (draft.backend === "redis") body.redis_password = draft.redis_password;
      await apiClient.put(`/rate-limit-settings/${pathNs}`, body);
      setMessage({ severity: "success", text: SAVED_TEXT });
      onSaved(row.namespace);
    } catch (err) {
      setMessage({ severity: "error", text: err?.response?.data?.errors?.[0]?.detail || "Failed to save the settings." });
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    setBusy(true);
    setMessage(null);
    try {
      await apiClient.delete(`/rate-limit-settings/${pathNs}`);
      setMessage({ severity: "success", text: DELETED_TEXT });
      setBusy(false);
      onDeleted(row.namespace);
    } catch (err) {
      setMessage({ severity: "error", text: err?.response?.data?.errors?.[0]?.detail || "Failed to delete the settings." });
      setBusy(false);
    }
  };

  return (
    <Section title={title} data-testid={`rate-limit-ns-${row.namespace || "default"}`} sx={{ mb: 2 }}>
      {warning && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          {warning}
        </Alert>
      )}
      {message && (
        <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
          {message.text}
        </Alert>
      )}
      <Stack spacing={2} component="fieldset" sx={{ border: 0, p: 0, m: 0 }} aria-label={title}>
        <TextField select label="Counter storage" value={draft.backend} onChange={(e) => set("backend", e.target.value)} sx={{ maxWidth: 360 }}>
          <MenuItem value="memory">Memory (each edge counts on its own)</MenuItem>
          <MenuItem value="redis">Redis (shared by the edges)</MenuItem>
        </TextField>
        {draft.backend === "redis" && (
          <>
            <TextField
              label="Redis URL"
              value={draft.redis_url}
              onChange={(e) => set("redis_url", e.target.value)}
              error={!!errors.redis_url}
              helperText={errors.redis_url || "For example redis://redis.internal:6379/0. Put the password in the field below, not in the URL."}
              fullWidth
            />
            <SecretPicker
              id={`redis-password-${row.namespace || "default"}`}
              label="Redis password"
              value={draft.redis_password}
              onChange={(v) => set("redis_password", v)}
              helperText={errors.redis_password}
            />
          </>
        )}
        <FormControlLabel
          control={<Switch checked={draft.fail_open} onChange={(e) => set("fail_open", e.target.checked)} />}
          label="Allow requests when the counter storage is unavailable (fail open)"
        />
        <Box sx={{ display: "flex", gap: 1 }}>
          <PrimaryButton onClick={save} disabled={busy}>
            Save
          </PrimaryButton>
          {row.namespace !== "" && row.saved && (
            <Button color="error" onClick={remove} disabled={busy}>
              Delete settings
            </Button>
          )}
          {removable && <Button onClick={() => onRemove(row.namespace)}>Remove</Button>}
        </Box>
      </Stack>
    </Section>
  );
};

const RateLimitingSettings = () => {
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [added, setAdded] = useState([]);
  const [notice, setNotice] = useState(null); // { namespace, text } for the remounted fieldset
  const [newNs, setNewNs] = useState("");

  const load = useCallback(async () => {
    try {
      const res = await apiClient.get("/rate-limit-settings");
      setData(res.data?.data || { settings: [], llm_namespaces: [] });
      setError(null);
    } catch (err) {
      setError(err?.response?.data?.errors?.[0]?.detail || "Failed to load the rate limiting settings.");
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  if (error) return <Alert severity="error">{error}</Alert>;
  if (!data) return <CircularProgress />;

  const llmNamespaces = data.llm_namespaces || [];
  const rows = namespaceRows(data.settings, llmNamespaces, added);
  const defaultRow = rows[0];
  const addNamespace = () => {
    const ns = newNs.trim();
    if (ns && !["default", "global"].includes(ns.toLowerCase()) && !rows.some((r) => r.namespace === ns)) {
      setAdded([...added, ns]);
      setNotice(null); // a re-added namespace starts without the old confirmation
    }
    setNewNs("");
  };

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge">Rate limiting</Typography>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Where Microgateways keep their rate-limit counters, per namespace. A namespace without settings of its own
          uses the Default; with no Default either, each edge counts in memory. The limits themselves are set on each
          LLM (LLM Editor, Rate limits).
        </Typography>
        {rows.map((row) => (
          <NamespaceFieldset
            // Remounted when the row is saved, so the form (and the stored
            // password the picker keeps across a mode toggle) starts from
            // the saved state.
            key={`${row.namespace || "default"}@${row.updated_at || ""}`}
            row={row}
            warning={fallbackWarning(row, defaultRow, llmNamespaces)}
            notice={notice?.namespace === row.namespace ? notice.text : null}
            removable={row.namespace !== "" && !row.saved && !llmNamespaces.includes(row.namespace)}
            onSaved={(ns) => {
              setNotice({ namespace: ns, text: SAVED_TEXT });
              load();
            }}
            onDeleted={(ns) => {
              setNotice({ namespace: ns, text: DELETED_TEXT });
              setAdded(added.filter((a) => a !== ns));
              load();
            }}
            onRemove={(ns) => setAdded(added.filter((a) => a !== ns))}
          />
        ))}
        <Stack direction="row" spacing={1} alignItems="center">
          <TextField size="small" label="Namespace" value={newNs} onChange={(e) => setNewNs(e.target.value)} />
          <Button onClick={addNamespace} disabled={!newNs.trim()}>
            Add namespace
          </Button>
        </Stack>
        {data.client_address && (
          <Section title="Limits per address" sx={{ mt: 2 }}>
            <Typography variant="body2">
              Your address as AI Studio sees it: <strong>{data.client_address}</strong>
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
              AI Studio limits sign-in attempts per address, among others. If this is the address of your proxy or load
              balancer, everyone behind it shares one limit. Set TRUSTED_PROXIES to the addresses of all your proxies that
              add the client&apos;s address to X-Forwarded-For, and restart AI Studio.
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
              If it only passes connections on (TCP) or replaces the client&apos;s address, as some Kubernetes services do,
              don&apos;t list it: set TRUSTED_PROXIES to none, also if its address is private. Everyone behind it then
              counts as one address.
            </Typography>
          </Section>
        )}
      </ContentBox>
    </StyledPaper>
  );
};

export default RateLimitingSettings;
