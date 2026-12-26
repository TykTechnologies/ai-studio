import React, { useState } from "react";
import { Checkbox, FormControlLabel, MenuItem, Stack, TextField } from "@mui/material";
import { useDebounce } from "use-debounce";
import { SOURCE_LABELS } from "./format";

// An agent type id as the API takes it; anything else would be a 400.
const VALID_TYPE = /^[A-Za-z0-9_.:-]{1,255}$/;

/**
 * The agent filters of a proxy log list: their inputs, and the request
 * params they stand for. The session id is the client's own text, so it is
 * kept out of the URL.
 */
export const useProxyLogAgentFilters = () => {
  const [filters, setFilters] = useState({ type: "", source: "", session: "", versionFlagged: false, typeMismatch: false });
  const [settled] = useDebounce(filters, 500);
  const [params, setParams] = useState({});
  const next = {};
  if (VALID_TYPE.test(settled.type.trim())) next.agent_type_id = settled.type.trim();
  if (settled.source) next.agent_type_source = settled.source;
  if (settled.session.trim()) next.session_id = settled.session.trim();
  if (settled.versionFlagged) next.agent_version_flagged = true;
  if (settled.typeMismatch) next.agent_type_mismatch = true;
  // The same params keep their identity, so they can be a dependency.
  if (JSON.stringify(next) !== JSON.stringify(params)) setParams(next);
  return { filters, setFilters, params };
};

const ProxyLogAgentFilters = ({ filters, onChange }) => {
  const set = (field) => (e) => onChange({ ...filters, [field]: e.target.value });
  const invalid = Boolean(filters.type.trim()) && !VALID_TYPE.test(filters.type.trim());
  return (
    <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap" }}>
      <TextField
        size="small"
        label="Agent type"
        placeholder="claude_code"
        value={filters.type}
        onChange={set("type")}
        error={invalid}
        helperText={invalid ? "An agent type ID, such as claude_code" : undefined}
      />
      <TextField select size="small" label="Agent type source" value={filters.source} onChange={set("source")} sx={{ minWidth: 200 }}>
        <MenuItem value="">Any</MenuItem>
        {Object.entries(SOURCE_LABELS).map(([value, label]) => (
          <MenuItem key={value} value={value}>
            {label}
          </MenuItem>
        ))}
      </TextField>
      <TextField size="small" label="Session ID" value={filters.session} onChange={set("session")} />
      {[
        ["versionFlagged", "Only agent versions too old or blocked"],
        ["typeMismatch", "Only agent types unexpected or missing"],
      ].map(([field, label]) => (
        <FormControlLabel
          key={field}
          control={
            <Checkbox
              size="small"
              checked={filters[field]}
              onChange={(e) => onChange({ ...filters, [field]: e.target.checked })}
            />
          }
          label={label}
        />
      ))}
    </Stack>
  );
};

export default ProxyLogAgentFilters;
