import React, { useEffect, useState } from "react";
import { Alert, CircularProgress, FormControlLabel, Stack, Switch, TextField, Typography } from "@mui/material";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import { apiErrorText } from "../components/token-auth/tokenAuthApi";
import { useUnsavedChangesGuard } from "../../components/unsaved-changes";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Settings > Context ledger (TAS-103): whether Microgateways record the
// context ledger, and how many days its raw rows are kept. Full
// administrators, in the Enterprise Edition (api/nav.go, routes.js,
// AdminRoutes.js).

const days = (n) => `${n} ${n === 1 ? "day" : "days"}`;

const ContextLedgerSettings = () => {
  const [stored, setStored] = useState(null);
  const [enabled, setEnabled] = useState(false);
  const [retention, setRetention] = useState(""); // as typed
  const [loadError, setLoadError] = useState(null);
  const [message, setMessage] = useState(null);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);

  const show = (settings) => {
    setStored(settings);
    setEnabled(settings.enabled);
    setRetention(String(settings.retention_days));
  };

  useEffect(() => {
    apiClient
      .get("/ledger-settings")
      .then((res) => show(res.data.data))
      .catch((err) => setLoadError(apiErrorText(err, "Failed to load the context ledger's settings.")));
  }, []);

  const dirty = !!stored && (enabled !== stored.enabled || retention !== String(stored.retention_days));
  useUnsavedChangesGuard(dirty);

  if (loadError) return <Alert severity="error">{loadError}</Alert>;
  if (!stored) return <CircularProgress />;

  const max = stored.max_retention_days;
  const retentionDays = Number(retention);
  const valid = Number.isInteger(retentionDays) && retentionDays >= 1 && retentionDays <= max;
  const rangeText = `1 to ${max}${stored.database === "sqlite" ? ". Studio on SQLite keeps less than on PostgreSQL." : "."}`;

  const save = async () => {
    setConfirming(false);
    setBusy(true);
    setMessage(null);
    try {
      const res = await apiClient.put("/ledger-settings", { enabled, retention_days: retentionDays });
      show(res.data.data);
      setMessage({ severity: "success", text: "Saved. Edges get a change with their next configuration push." });
    } catch (err) {
      setMessage({ severity: "error", text: apiErrorText(err, "Failed to save the settings.") });
    } finally {
      setBusy(false);
    }
  };

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge">Context ledger</Typography>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          The context ledger records what the context of each coding agent call was made of, by category, without any
          content. Studio gets it only from Enterprise Microgateways that send their analytics to Studio.
        </Typography>
        {message && (
          <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
            {message.text}
          </Alert>
        )}
        <Section title="Recording and retention">
          <Stack spacing={2} alignItems="flex-start">
            <FormControlLabel
              control={<Switch checked={enabled} disabled={busy} onChange={(e) => setEnabled(e.target.checked)} />}
              label="Record the context ledger"
            />
            {stored.enabled && !enabled && (
              <Alert severity="info">
                Switching it off stops the recording. What is already stored is kept until its retention ends.
              </Alert>
            )}
            <TextField
              type="number"
              label="Retention (days)"
              value={retention}
              disabled={busy}
              onChange={(e) => setRetention(e.target.value)}
              error={!valid}
              helperText={valid ? `How long the detailed records are kept: ${rangeText}` : `Enter a whole number from ${rangeText}`}
              inputProps={{ min: 1, max }}
              sx={{ width: 360, maxWidth: "100%" }}
            />
            <PrimaryButton
              onClick={() => (retentionDays < stored.retention_days ? setConfirming(true) : save())}
              disabled={busy || !dirty || !valid}
            >
              Save
            </PrimaryButton>
          </Stack>
        </Section>
      </ContentBox>
      <ConfirmationDialog
        open={confirming}
        title="Shorten the retention?"
        message={`The retention goes from ${days(stored.retention_days)} to ${days(retentionDays)}. Detailed records older than that are deleted within minutes and cannot be restored.`}
        buttonLabel="Shorten and delete"
        primaryButtonComponent="danger"
        iconName="hexagon-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        onConfirm={save}
        onCancel={() => setConfirming(false)}
      />
    </StyledPaper>
  );
};

export default ContextLedgerSettings;
