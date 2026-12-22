import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  Drawer,
  IconButton,
  List,
  ListItem,
  Stack,
  Switch,
  Tooltip,
  Typography,
} from "@mui/material";
import CloseIcon from "@mui/icons-material/Close";
import ArrowUpwardIcon from "@mui/icons-material/ArrowUpward";
import ArrowDownwardIcon from "@mui/icons-material/ArrowDownward";
import DragIndicatorIcon from "@mui/icons-material/DragIndicator";
import EditOutlinedIcon from "@mui/icons-material/EditOutlined";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutline";
import apiClient from "../../../utils/apiClient";
import RateLimitRuleForm from "./RateLimitRuleForm";
import { describeLimit, fromFormRule, move, newRule, toFormRule, toPayload, usesIdentity } from "./rateLimitRules";

let draftKeys = 0;
const NO_OLDER_EDGES = { some: false, edges: [] };
const olderEdgesOf = ({ some_edges_without_identity_limits: some = false, edges_without_identity_limits: edges = [] }) => ({
  some,
  edges,
});
const olderEdgesText = ({ some, edges }) => {
  if (!some) {
    return "Could not check whether every connected Microgateway limits by signed-in user and agent type. Older ones skip those rules.";
  }
  if (edges.length === 0) {
    return "Some connected Microgateways are too old to limit by signed-in user or agent type, and skip those rules. Ask an administrator to upgrade them.";
  }
  return `These Microgateways are too old to limit by signed-in user or agent type, and skip those rules: ${edges
    .map((e) => e.edge_id)
    .join(", ")}. Upgrade them to enforce the rules everywhere.`;
};
// Rules not saved yet have no id; key keeps them apart in the list.
const withKey = (rule) => ({ ...rule, key: rule.id ? `id-${rule.id}` : `new-${++draftKeys}` });
const blankRule = () => ({ ...newRule(), key: undefined });

/**
 * The rate limits of one LLM (TAS-50), in evaluation order. Edits stay in
 * the drawer until Save, which replaces the whole set with the version it
 * was loaded at: when someone else saved in between, the API answers 409
 * and the drawer keeps the edits on screen and offers a reload. readOnly
 * (no LLM write) shows the rules without edit controls. onRules gets the
 * stored rules after each load and save. hasAllowedModels (whether the LLM
 * has an allowed-models list) feeds the rule form's warnings. startAdding
 * opens the add-rule form once the rules have loaded, so the load cannot
 * wipe a rule added meanwhile (ignored when readOnly).
 */
const RateLimitsDrawer = ({
  open,
  onClose,
  llmId,
  llmName,
  modelOptions = [],
  hasAllowedModels,
  readOnly = false,
  startAdding = false,
  onRules,
}) => {
  const onRulesRef = useRef(onRules);
  onRulesRef.current = onRules;
  const [rules, setRules] = useState([]);
  const [version, setVersion] = useState(0);
  // Microgateways that skip rules by identity: some (null = not known), and
  // which, for callers who may list Microgateways.
  const [olderEdges, setOlderEdges] = useState(NO_OLDER_EDGES);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [error, setError] = useState(null);
  const [conflict, setConflict] = useState(false);
  const [editing, setEditing] = useState(null); // form rule being edited
  const [dragFrom, setDragFrom] = useState(null);
  const [confirmClose, setConfirmClose] = useState(false);
  const pendingAdd = useRef(false); // startAdding, until the next successful load

  // Closing with unsaved edits asks first: they would be lost.
  const requestClose = () => (dirty ? setConfirmClose(true) : onClose());
  const discardAndClose = () => {
    setConfirmClose(false);
    setDirty(false);
    onClose();
  };

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    setConflict(false);
    try {
      const res = await apiClient.get(`/llms/${llmId}/rate-limit-rules`);
      const data = res.data?.data || {};
      setRules((data.rules || []).map(withKey));
      setVersion(data.version || 0);
      setOlderEdges(olderEdgesOf(data));
      setDirty(false);
      onRulesRef.current?.(data.rules || []);
      if (pendingAdd.current) {
        pendingAdd.current = false;
        setEditing(blankRule());
      }
    } catch (err) {
      setError(err?.response?.data?.errors?.[0]?.detail || "Failed to load the rate limits.");
    } finally {
      setLoading(false);
    }
  }, [llmId]);

  useEffect(() => {
    pendingAdd.current = open && startAdding && !readOnly;
    if (open && llmId) load();
  }, [open, llmId, load, startAdding, readOnly]);

  const change = (next) => {
    setRules(next);
    setDirty(true);
  };

  const applyRule = (formRule) => {
    const rule = { ...fromFormRule(formRule), key: formRule.key, counter_group: formRule.counter_group };
    const exists = rules.some((r) => r.key === formRule.key);
    change(exists ? rules.map((r) => (r.key === formRule.key ? { ...r, ...rule } : r)) : [...rules, withKey(rule)]);
    setEditing(null);
  };

  const save = async () => {
    setSaving(true);
    setError(null);
    setConflict(false);
    try {
      const res = await apiClient.put(`/llms/${llmId}/rate-limit-rules`, { version, rules: toPayload(rules) });
      const data = res.data?.data || {};
      setRules((data.rules || []).map(withKey));
      setVersion(data.version || 0);
      setOlderEdges(olderEdgesOf(data));
      setDirty(false);
      onRulesRef.current?.(data.rules || []);
    } catch (err) {
      if (err?.response?.status === 409) {
        setConflict(true);
      } else {
        setError(err?.response?.data?.errors?.[0]?.detail || "Failed to save the rate limits.");
      }
    } finally {
      setSaving(false);
    }
  };

  const onDrop = (to) => {
    if (dragFrom !== null && dragFrom !== to) change(move(rules, dragFrom, to));
    setDragFrom(null);
  };

  return (
    <Drawer
      anchor="right"
      open={open}
      onClose={requestClose}
      // The top nav sits above drawers; start below it so the heading shows.
      PaperProps={{
        "data-testid": "rate-limits-drawer",
        sx: {
          width: { xs: "100%", sm: 560 },
          top: "var(--studio-header-height)",
          height: "calc(100% - var(--studio-header-height))",
        },
      }}
    >
      <Box sx={{ p: 2, display: "flex", alignItems: "center", justifyContent: "space-between" }}>
        <Box>
          <Typography variant="h6" component="h2">
            Rate limits
          </Typography>
          {llmName && (
            <Typography variant="body2" color="text.secondary">
              {llmName}
            </Typography>
          )}
        </Box>
        <IconButton aria-label="Close rate limits" onClick={requestClose}>
          <CloseIcon />
        </IconButton>
      </Box>
      <Box sx={{ px: 2, pb: 2, overflowY: "auto", flex: 1 }}>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Enforced by Microgateways, in this order: the first enforce rule a request breaches refuses it with
          429. Studio's embedded gateway does not apply them.
        </Typography>
        {olderEdges.some !== false && rules.some((r) => r.enabled && usesIdentity(r)) && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            {olderEdgesText(olderEdges)}
          </Alert>
        )}
        {conflict && (
          <Alert
            severity="warning"
            sx={{ mb: 2 }}
            action={
              <Button color="inherit" size="small" onClick={load}>
                Reload
              </Button>
            }
          >
            Someone else changed these rate limits since you opened them, so your changes were not saved. They are
            still shown here; reload to see the current rules (your unsaved changes will be discarded).
          </Alert>
        )}
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
            {error}
          </Alert>
        )}
        {loading ? (
          <Box sx={{ display: "flex", justifyContent: "center", p: 4 }}>
            <CircularProgress size={28} />
          </Box>
        ) : rules.length === 0 ? (
          <Typography color="text.secondary">No rate limits on this LLM.</Typography>
        ) : (
          <List disablePadding>
            {rules.map((rule, i) => (
              <ListItem
                key={rule.key}
                data-testid="rate-limit-rule"
                divider
                draggable={!readOnly}
                onDragStart={() => setDragFrom(i)}
                onDragOver={(e) => !readOnly && e.preventDefault()}
                onDrop={() => onDrop(i)}
                sx={{ alignItems: "flex-start", gap: 1, opacity: rule.enabled ? 1 : 0.6 }}
              >
                {!readOnly && <DragIndicatorIcon fontSize="small" sx={{ mt: 0.5, cursor: "grab", color: "text.secondary" }} />}
                <Box sx={{ flex: 1, minWidth: 0 }}>
                  <Stack direction="row" spacing={1} alignItems="center">
                    <Typography fontWeight={600}>{rule.name}</Typography>
                    {rule.action === "log" && <Chip size="small" label="Log only" />}
                    {!rule.enabled && <Chip size="small" label="Disabled" />}
                  </Stack>
                  <Typography variant="body2" color="text.secondary">
                    {describeLimit(rule)}
                  </Typography>
                  {(rule.models || []).length > 0 && (
                    <Typography variant="body2" color="text.secondary">
                      Models: {rule.models.join(", ")}
                    </Typography>
                  )}
                  {Object.keys(rule.match || {}).length > 0 && (
                    <Typography variant="body2" color="text.secondary">
                      When {Object.entries(rule.match).map(([k, v]) => `${k} = ${v}`).join(", ")}
                    </Typography>
                  )}
                </Box>
                {!readOnly && (
                  <Stack direction="row" alignItems="center">
                    <Tooltip title={rule.enabled ? "Disable" : "Enable"}>
                      <Switch
                        size="small"
                        checked={rule.enabled}
                        inputProps={{ "aria-label": `Enable ${rule.name}` }}
                        onChange={(e) => change(rules.map((r) => (r.key === rule.key ? { ...r, enabled: e.target.checked } : r)))}
                      />
                    </Tooltip>
                    <IconButton size="small" aria-label={`Move ${rule.name} up`} disabled={i === 0} onClick={() => change(move(rules, i, i - 1))}>
                      <ArrowUpwardIcon fontSize="small" />
                    </IconButton>
                    <IconButton
                      size="small"
                      aria-label={`Move ${rule.name} down`}
                      disabled={i === rules.length - 1}
                      onClick={() => change(move(rules, i, i + 1))}
                    >
                      <ArrowDownwardIcon fontSize="small" />
                    </IconButton>
                    <IconButton size="small" aria-label={`Edit ${rule.name}`} onClick={() => setEditing(toFormRule(rule))}>
                      <EditOutlinedIcon fontSize="small" />
                    </IconButton>
                    <IconButton size="small" aria-label={`Delete ${rule.name}`} onClick={() => change(rules.filter((r) => r.key !== rule.key))}>
                      <DeleteOutlineIcon fontSize="small" />
                    </IconButton>
                  </Stack>
                )}
              </ListItem>
            ))}
          </List>
        )}
      </Box>
      {!readOnly && (
        <Box sx={{ p: 2, display: "flex", gap: 1, justifyContent: "space-between", borderTop: 1, borderColor: "divider" }}>
          <Button onClick={() => setEditing(blankRule())} disabled={loading}>
            Add rate limit
          </Button>
          <Button variant="contained" onClick={save} disabled={!dirty || saving || loading}>
            {saving ? "Saving…" : "Save"}
          </Button>
        </Box>
      )}
      <Dialog open={confirmClose} onClose={() => setConfirmClose(false)} aria-labelledby="rate-limits-discard-title">
        <DialogTitle id="rate-limits-discard-title">Discard unsaved changes?</DialogTitle>
        <DialogContent>
          <DialogContentText>Your changes to these rate limits have not been saved.</DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setConfirmClose(false)}>Keep editing</Button>
          <Button color="error" onClick={discardAndClose}>
            Discard
          </Button>
        </DialogActions>
      </Dialog>
      <RateLimitRuleForm
        open={!!editing}
        rule={editing}
        modelOptions={modelOptions}
        llm={{ name: llmName, hasAllowedModels }}
        onSave={applyRule}
        onCancel={() => setEditing(null)}
      />
    </Drawer>
  );
};

export default RateLimitsDrawer;
