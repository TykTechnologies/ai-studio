import React, { useState } from "react";
import { Alert, Button, Dialog, DialogActions, DialogContent, DialogTitle, MenuItem, Stack, TextField } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { filledByText, isStarter, possibleParents, suggestKey } from "./categories";

/**
 * Adds a category to the draft on the page, or changes one. Nothing is stored
 * until the draft is saved; the API checks the values then.
 */
const CategoryDialog = ({ category, categories, onClose, onDone }) => {
  const isNew = !category;
  const [form, setForm] = useState(category || { key: null, name: "", description: "", parent: "" });
  const [error, setError] = useState("");
  const starter = !isNew && isStarter(category);
  const key = form.key ?? suggestKey(form.name, form.parent);
  const field = (name) => ({
    value: form[name],
    onChange: (e) => setForm({ ...form, [name]: e.target.value }),
    size: "small",
    fullWidth: true,
  });

  const done = (e) => {
    e.preventDefault();
    if (isNew && categories.some((c) => c.key === key.trim())) {
      setError("There is a category with this key already.");
      return;
    }
    onDone({ ...form, key: key.trim(), name: form.name.trim(), description: form.description.trim() });
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={done}>
        <DialogTitle>{isNew ? "Add category" : `Edit ${category.name}`}</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ pt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            <TextField {...field("name")} label="Name" required />
            {!starter && (
              <TextField
                {...field("parent")}
                select
                label="Part of"
                helperText={filledByText(categories, form.parent)}
                slotProps={{ select: { displayEmpty: true }, inputLabel: { shrink: true } }}
              >
                <MenuItem value="">Nothing</MenuItem>
                {possibleParents(categories, category?.key).map((c) => (
                  <MenuItem key={c.key} value={c.key} sx={{ pl: 2 + 2 * c.depth }}>
                    {c.name}
                  </MenuItem>
                ))}
              </TextField>
            )}
            {isNew && (
              <TextField
                {...field("key")}
                value={key}
                label="Key"
                required
                helperText="Lower-case letters, digits and underscores, with single dots between them. The same key is the same category in every taxonomy. It cannot be changed later."
              />
            )}
            <TextField
              {...field("description")}
              label="Description"
              multiline
              minRows={2}
              helperText="The classifier model reads this to choose the category."
              slotProps={{ htmlInput: { maxLength: 500 } }}
            />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit">{isNew ? "Add" : "Apply"}</PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

export default CategoryDialog;
