import React, { useEffect, useState } from "react";
import {
  Autocomplete,
  Box,
  Button,
  TextField,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { listAll } from "../../utils/listAll";

export const SECRET_REF_PREFIX = "$SECRET/";
// What the API returns for a stored literal value, and takes back to keep it.
export const REDACTED = "[redacted]";

export const secretNameOf = (value) =>
  typeof value === "string" && value.startsWith(SECRET_REF_PREFIX) ? value.slice(SECRET_REF_PREFIX.length) : null;

/**
 * A credential field that holds either a stored secret ($SECRET/name, chosen
 * from the Secrets list) or a typed value. A typed value is masked, and a
 * value already stored comes back from the API as "[redacted]": it is shown
 * as set, never in clear, and sent back unchanged unless replaced or
 * cleared. value and onChange carry the string the API takes.
 */
const SecretPicker = ({ label, value = "", onChange, helperText, disabled = false, id = "secret-picker" }) => {
  const [mode, setMode] = useState(secretNameOf(value) !== null ? "secret" : "value");
  const [secrets, setSecrets] = useState([]);
  const [loadError, setLoadError] = useState(false);
  // A value stored when the picker opened: switching back to Value keeps it
  // rather than clearing it.
  const [initial] = useState(value);

  useEffect(() => {
    setMode(secretNameOf(value) !== null ? "secret" : "value");
  }, [value]);

  useEffect(() => {
    if (mode !== "secret") return;
    let live = true;
    listAll(apiClient, "/secrets")
      .then((res) => live && setSecrets((res.data?.data || []).map((s) => s.attributes?.var_name).filter(Boolean)))
      .catch(() => live && setLoadError(true));
    return () => {
      live = false;
    };
  }, [mode]);

  const stored = value === REDACTED;

  return (
    <Box>
      <Typography variant="body2" sx={{ mb: 0.5 }} id={`${id}-label`}>
        {label}
      </Typography>
      <ToggleButtonGroup
        size="small"
        exclusive
        value={mode}
        disabled={disabled}
        aria-labelledby={`${id}-label`}
        onChange={(_, next) => {
          if (!next || next === mode) return;
          setMode(next);
          onChange(next === "secret" ? SECRET_REF_PREFIX : initial === REDACTED ? REDACTED : "");
        }}
        sx={{ mb: 1 }}
      >
        <ToggleButton value="secret">Stored secret</ToggleButton>
        <ToggleButton value="value">Value</ToggleButton>
      </ToggleButtonGroup>
      {mode === "secret" ? (
        <Autocomplete
          options={secrets}
          value={secretNameOf(value) || null}
          disabled={disabled}
          // Clearing keeps the picker on Stored secret, with no secret chosen.
          onChange={(_, name) => onChange(SECRET_REF_PREFIX + (name || ""))}
          renderInput={(params) => (
            <TextField
              {...params}
              label="Secret"
              helperText={loadError ? "Could not load the stored secrets" : helperText}
              error={loadError}
            />
          )}
        />
      ) : stored ? (
        <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
          <Typography variant="body2" color="text.secondary">
            A value is set (hidden).
          </Typography>
          <Button size="small" disabled={disabled} onClick={() => onChange("")}>
            Replace or clear
          </Button>
        </Box>
      ) : (
        <TextField
          fullWidth
          type="password"
          label="Value"
          value={value}
          disabled={disabled}
          autoComplete="new-password"
          onChange={(e) => onChange(e.target.value)}
          helperText={helperText || (value ? "" : "Not set")}
        />
      )}
    </Box>
  );
};

export default SecretPicker;
