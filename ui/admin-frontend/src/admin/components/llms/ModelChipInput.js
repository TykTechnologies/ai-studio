import React, { useState } from "react";
import { Box, Chip, IconButton, Stack, TextField } from "@mui/material";
import AddIcon from "@mui/icons-material/Add";

// ModelChipInput edits a list of model names or patterns as chips: a text
// field (Enter or the add button appends its trimmed value) and one deletable
// chip per entry. The model provider form uses it for Allowed Models and for
// Bedrock's Selectable Models. With unique, an entry already in the list is
// not added again. Deleting a chip removes that entry only. onChange gets
// the new list.
export default function ModelChipInput({
  values,
  onChange,
  label,
  placeholder,
  unique = false,
  error,
  helperText,
  inputTestId,
  addLabel,
}) {
  const [draft, setDraft] = useState("");
  const list = values || [];

  const add = () => {
    const value = draft.trim();
    if (!value) return;
    if (!(unique && list.includes(value))) onChange([...list, value]);
    setDraft("");
  };

  return (
    <>
      <Box sx={{ display: "flex", gap: 1, mb: 2 }}>
        <TextField
          fullWidth
          label={label}
          value={draft}
          autoComplete="off"
          onChange={(e) => setDraft(e.target.value)}
          placeholder={placeholder}
          error={!!error}
          helperText={helperText}
          inputProps={inputTestId ? { "data-testid": inputTestId } : undefined}
          onKeyPress={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              add();
            }
          }}
        />
        <IconButton onClick={add} sx={{ ml: 1 }} aria-label={addLabel}>
          <AddIcon />
        </IconButton>
      </Box>
      <Stack direction="row" spacing={1} flexWrap="wrap" sx={{ gap: 1 }}>
        {list.map((value, index) => (
          <Chip key={index} label={value} onDelete={() => onChange(list.filter((_, i) => i !== index))} />
        ))}
      </Stack>
    </>
  );
}
