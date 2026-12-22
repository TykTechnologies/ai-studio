import React, { useEffect, useState } from "react";
import {
  Alert,
  Autocomplete,
  Box,
  Button,
  Checkbox,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControl,
  FormControlLabel,
  FormGroup,
  FormHelperText,
  FormLabel,
  IconButton,
  MenuItem,
  Stack,
  Switch,
  TextField,
  Typography,
} from "@mui/material";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutline";
import {
  ACTIONS,
  DIMENSIONS,
  LIMIT_TYPES,
  MATCH_KEYS,
  identityNotes,
  ruleWarnings,
  toggleDimension,
  validateRule,
} from "./rateLimitRules";

// What the value of a match condition is, where the label does not say.
const MATCH_HELP = {
  api_key:
    "The SHA-256 hex of the credential (the text after Bearer), or the api_key_id an auth plugin sets; never the key itself",
  identity_user_id: "The Studio user's id",
  agent_type: "The agent type's id, for example claude_code",
};

/**
 * Add or edit one rate-limit rule (form shape: rateLimitRules.toFormRule).
 * onSave gets the rule back once it passes validateRule; the drawer keeps it
 * until the whole set is saved. llm ({ name, hasAllowedModels }) feeds the
 * warnings about rules that never apply or count without bound.
 */
const RateLimitRuleForm = ({ open, rule, modelOptions = [], llm, onSave, onCancel }) => {
  const [draft, setDraft] = useState(rule);
  const [errors, setErrors] = useState({});

  useEffect(() => {
    setDraft(rule);
    setErrors({});
  }, [rule]);

  if (!draft) return null;

  const set = (field, value) => setDraft((d) => ({ ...d, [field]: value }));
  // Rules live on one LLM, so counting by LLM changes nothing: offered only
  // on rules that already have it (imported from the plugin).
  const dimensions = DIMENSIONS.filter((d) => d.value !== "llm_slug" || rule?.dimensions?.includes("llm_slug"));
  const warnings = ruleWarnings(draft, llm);
  const notes = identityNotes(draft);
  const setMatch = (i, field, value) =>
    set("match", draft.match.map((m, j) => (j === i ? { ...m, [field]: value } : m)));

  const submit = () => {
    const found = validateRule(draft);
    setErrors(found);
    if (Object.keys(found).length === 0) onSave(draft);
  };

  return (
    <Dialog open={open} onClose={onCancel} maxWidth="sm" fullWidth aria-labelledby="rate-limit-rule-title">
      <DialogTitle id="rate-limit-rule-title">{draft.id || draft.key ? "Edit rate limit" : "Add rate limit"}</DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: 1 }}>
          <TextField
            label="Name"
            value={draft.name}
            onChange={(e) => set("name", e.target.value)}
            error={!!errors.name}
            helperText={errors.name}
            required
            fullWidth
          />
          <Stack direction="row" spacing={2}>
            <TextField
              select
              label="Limit type"
              value={draft.limit_type}
              onChange={(e) => set("limit_type", e.target.value)}
              sx={{ flex: 1 }}
            >
              {LIMIT_TYPES.map((o) => (
                <MenuItem key={o.value} value={o.value}>
                  {o.label}
                </MenuItem>
              ))}
            </TextField>
            <TextField
              label="Limit"
              type="number"
              value={draft.limit_value}
              onChange={(e) => set("limit_value", e.target.value)}
              error={!!errors.limit_value}
              helperText={errors.limit_value}
              inputProps={{ min: 1 }}
              required
              sx={{ flex: 1 }}
            />
            {draft.limit_type !== "concurrent" && (
              <TextField
                label="Window (seconds)"
                type="number"
                value={draft.window_seconds}
                onChange={(e) => set("window_seconds", e.target.value)}
                error={!!errors.window_seconds}
                helperText={errors.window_seconds}
                inputProps={{ min: 10, max: 3600 }}
                sx={{ flex: 1 }}
              />
            )}
          </Stack>
          <TextField select label="Action" value={draft.action} onChange={(e) => set("action", e.target.value)}>
            {ACTIONS.map((o) => (
              <MenuItem key={o.value} value={o.value}>
                {o.label}
              </MenuItem>
            ))}
          </TextField>
          <Autocomplete
            multiple
            freeSolo
            options={modelOptions}
            value={draft.models}
            onChange={(_, value) => set("models", value.map((v) => v.trim()).filter(Boolean))}
            renderInput={(params) => (
              <TextField
                {...params}
                label="Models"
                helperText="Which requested models the rule applies to (a filter). Empty applies it to every model."
              />
            )}
          />
          <FormControl error={!!errors.dimensions} component="fieldset">
            <FormLabel component="legend">Count separately for each</FormLabel>
            <FormGroup row>
              {dimensions.map((d) => (
                <FormControlLabel
                  key={d.value}
                  control={
                    <Checkbox
                      checked={draft.dimensions.includes(d.value)}
                      onChange={() => set("dimensions", toggleDimension(draft.dimensions, d.value))}
                    />
                  }
                  label={d.label}
                />
              ))}
            </FormGroup>
            <FormHelperText error={false}>
              How the limit is split: one counter for each value of what is ticked. Nothing ticked, with a match
              condition, is one shared counter. Tick Requested model for a separate limit per model; otherwise the
              listed models share one limit.
            </FormHelperText>
            {errors.dimensions && <FormHelperText>{errors.dimensions}</FormHelperText>}
          </FormControl>
          <Box>
            <Typography variant="body2" color="text.secondary">
              Match conditions: the rule applies only when every condition holds.
            </Typography>
            {draft.match.map((m, i) => (
              <Stack direction="row" spacing={1} key={i} sx={{ mt: 1 }} alignItems="center">
                <TextField
                  select
                  label="Dimension"
                  value={m.key}
                  onChange={(e) => setMatch(i, "key", e.target.value)}
                  sx={{ minWidth: 160 }}
                  inputProps={{ "aria-label": `Condition ${i + 1} dimension` }}
                >
                  {MATCH_KEYS.map((k) => (
                    <MenuItem key={k.value} value={k.value}>
                      {k.label}
                    </MenuItem>
                  ))}
                </TextField>
                <TextField
                  label="Value"
                  value={m.value}
                  onChange={(e) => setMatch(i, "value", e.target.value)}
                  inputProps={{ "aria-label": `Condition ${i + 1} value` }}
                  helperText={MATCH_HELP[m.key]}
                  sx={{ flex: 1 }}
                />
                <IconButton aria-label={`Remove condition ${i + 1}`} onClick={() => set("match", draft.match.filter((_, j) => j !== i))}>
                  <DeleteOutlineIcon />
                </IconButton>
              </Stack>
            ))}
            {errors.match && <FormHelperText error>{errors.match}</FormHelperText>}
            <Button size="small" sx={{ mt: 1 }} onClick={() => set("match", [...draft.match, { key: "", value: "" }])}>
              Add condition
            </Button>
          </Box>
          {notes.map((n) => (
            <Alert severity="info" key={n}>
              {n}
            </Alert>
          ))}
          {warnings.map((w) => (
            <Alert severity="warning" key={w}>
              {w}
            </Alert>
          ))}
          <FormControlLabel
            control={<Switch checked={draft.enabled} onChange={(e) => set("enabled", e.target.checked)} />}
            label="Enabled"
          />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onCancel}>Cancel</Button>
        <Button variant="contained" onClick={submit}>
          Apply
        </Button>
      </DialogActions>
    </Dialog>
  );
};

export default RateLimitRuleForm;
