import React, { useEffect, useState } from "react";
import { Autocomplete, MenuItem, Stack, TextField } from "@mui/material";
import apiClient from "../../utils/apiClient";
import { SCOPE_LABELS } from "./format";

// Picks a spend scope: its type, then the App, LLM or Team by name (the org
// has no id). Team is offered only where Team scopes are detected
// (Enterprise with a valid license). value is { scopeType, scopeId }.

const LIST_PATHS = { app: "/apps", llm: "/llms", team: "/groups" };

export const scopeTypesFor = (teamScope) => ["app", "llm", ...(teamScope ? ["team"] : []), "org"];

const ScopePicker = ({ value, onChange, teamScope, disabled = false, error = "" }) => {
  const [options, setOptions] = useState([]);
  const [loading, setLoading] = useState(false);
  const path = LIST_PATHS[value.scopeType];

  useEffect(() => {
    let cancelled = false;
    setOptions([]);
    if (!path) return undefined;
    setLoading(true);
    apiClient
      .get(path, { params: { all: true } })
      .then((res) => {
        if (cancelled) return;
        setOptions((res.data?.data || []).map((o) => ({ id: String(o.id), name: o.attributes?.name || `#${o.id}` })));
      })
      .catch(() => !cancelled && setOptions([]))
      .finally(() => !cancelled && setLoading(false));
    return () => {
      cancelled = true;
    };
  }, [path]);

  const selected = options.find((o) => o.id === String(value.scopeId)) || null;

  return (
    <Stack direction={{ xs: "column", sm: "row" }} spacing={2}>
      <TextField
        select
        label="Scope"
        value={value.scopeType}
        onChange={(e) => onChange({ scopeType: e.target.value, scopeId: "" })}
        disabled={disabled}
        sx={{ minWidth: 160 }}
      >
        {scopeTypesFor(teamScope).map((t) => (
          <MenuItem key={t} value={t}>
            {SCOPE_LABELS[t]}
          </MenuItem>
        ))}
      </TextField>
      {path && (
        <Autocomplete
          options={options}
          loading={loading}
          value={selected}
          disabled={disabled}
          onChange={(_, o) => onChange({ scopeType: value.scopeType, scopeId: o ? o.id : "" })}
          getOptionLabel={(o) => o.name}
          isOptionEqualToValue={(o, v) => o.id === v.id}
          sx={{ flex: 1, minWidth: 220 }}
          renderInput={(params) => (
            <TextField {...params} label={`${SCOPE_LABELS[value.scopeType]} name`} error={Boolean(error)} helperText={error || " "} />
          )}
        />
      )}
    </Stack>
  );
};

export default ScopePicker;
