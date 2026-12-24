import React, { useState } from "react";
import { Alert, Button, Dialog, DialogActions, DialogContent, DialogTitle, Stack, TextField } from "@mui/material";
import { PrimaryButton } from "../../styles/sharedStyles";
import { taxonomyService } from "../../services/taxonomyService";
import { apiError } from "../coding-agents/format";

/**
 * Edits a taxonomy's name and description, or forks one: fork is { versionId, title } of the
 * published version to start from. onSaved gets the taxonomy.
 */
const TaxonomyDialog = ({ taxonomy, fork, onClose, onSaved }) => {
  const [form, setForm] = useState({ slug: "", name: taxonomy?.name || "", description: taxonomy?.description || "" });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const field = (name) => ({
    value: form[name],
    onChange: (e) => setForm({ ...form, [name]: e.target.value }),
    size: "small",
    fullWidth: true,
  });

  const save = async (e) => {
    e.preventDefault();
    setSaving(true);
    setError("");
    const input = { name: form.name.trim(), description: form.description.trim() };
    let saved;
    try {
      saved = fork
        ? await taxonomyService.fork({ from_version_id: fork.versionId, slug: form.slug.trim(), ...input })
        : await taxonomyService.rename(taxonomy.id, input);
    } catch (err) {
      setError(apiError(err, "Could not save the taxonomy."));
      setSaving(false);
      return;
    }
    onSaved(saved);
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={save}>
        <DialogTitle>{fork ? `Fork ${fork.title}` : `Edit ${taxonomy.name}`}</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ pt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            <TextField {...field("name")} label="Name" required />
            {fork && (
              <TextField
                {...field("slug")}
                label="Slug"
                required
                helperText="Lower-case letters, digits, and single dashes or underscores. It cannot be changed later."
              />
            )}
            <TextField {...field("description")} label="Description" multiline minRows={2} />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit" disabled={saving}>
            {fork ? "Fork" : "Save"}
          </PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

export default TaxonomyDialog;
