import React, { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, CircularProgress, FormControlLabel, Link, MenuItem, Stack, Switch, TextField, Typography } from "@mui/material";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import { apiErrorText } from "../components/token-auth/tokenAuthApi";
import ClassifierSection, { sampleOf } from "../components/ledger/ClassifierSection";
import { NEW_TRAFFIC_TEXT, TAXONOMIES_PATH } from "../components/taxonomies/categories";
import { taxonomyService } from "../services/taxonomyService";
import { useUnsavedChangesGuard } from "../../components/unsaved-changes";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Settings > Context ledger (TAS-103): whether Microgateways record the
// context ledger, how many days its raw rows are kept, and the taxonomy
// version and the classifier model it sorts content by (TAS-104). Full administrators, in the Enterprise Edition (api/nav.go, routes.js,
// AdminRoutes.js).

const days = (n) => `${n} ${n === 1 ? "day" : "days"}`;

// The published versions as { id, label }. 0 stands for the current version of
// Studio's own taxonomy, also after an upgrade brings a new one.
const versionChoices = (taxonomies) => [
  { id: 0, label: "Studio's own taxonomy, always its current version" },
  ...taxonomies.flatMap((t) =>
    t.versions.filter((v) => v.published_at).map((v) => ({ id: v.id, label: `${t.name}, version ${v.version}` })),
  ),
];

// The sample as a percentage; 100 before the first classifier.
const percentOf = (settings) => String(Number(((settings.classifier_sample || 1) * 100).toFixed(4)));

const ContextLedgerSettings = () => {
  const [stored, setStored] = useState(null);
  const [enabled, setEnabled] = useState(false);
  const [retention, setRetention] = useState(""); // as typed
  const [taxonomyVersion, setTaxonomyVersion] = useState(0);
  const [classifier, setClassifier] = useState(0); // an LLM's id, 0 for none
  const [percent, setPercent] = useState(""); // the sample, as typed
  const [report, setReport] = useState(null);
  const [reportError, setReportError] = useState("");
  const [taxonomies, setTaxonomies] = useState([]);
  const [taxonomyError, setTaxonomyError] = useState("");
  const [loadError, setLoadError] = useState(null);
  const [message, setMessage] = useState(null);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);

  const show = (settings) => {
    setStored(settings);
    setEnabled(settings.enabled);
    setRetention(String(settings.retention_days));
    setTaxonomyVersion(settings.taxonomy_version_id);
    setClassifier(settings.classifier_llm_id);
    setPercent(percentOf(settings));
  };

  const loadReport = () =>
    apiClient
      .get("/ledger-classifier")
      .then((res) => {
        setReport(res.data.data);
        setReportError("");
      })
      .catch((err) => setReportError(apiErrorText(err, "Failed to load what is known of the classifier.")));

  useEffect(() => {
    apiClient
      .get("/ledger-settings")
      .then((res) => show(res.data.data))
      .catch((err) => setLoadError(apiErrorText(err, "Failed to load the context ledger's settings.")));
    loadReport();
    taxonomyService
      .list()
      .then(setTaxonomies)
      .catch((err) => setTaxonomyError(apiErrorText(err, "Failed to load the taxonomies.")));
  }, []);

  const otherTaxonomy = !!stored && taxonomyVersion !== stored.taxonomy_version_id;
  const otherClassifier =
    !!stored &&
    (classifier !== stored.classifier_llm_id || (classifier !== 0 && percent !== percentOf(stored)));
  const dirty =
    !!stored &&
    (enabled !== stored.enabled || retention !== String(stored.retention_days) || otherTaxonomy || otherClassifier);
  useUnsavedChangesGuard(dirty);

  if (loadError) return <Alert severity="error">{loadError}</Alert>;
  if (!stored) return <CircularProgress />;

  const max = stored.max_retention_days;
  const retentionDays = Number(retention);
  const valid = Number.isInteger(retentionDays) && retentionDays >= 1 && retentionDays <= max;
  const sample = sampleOf(percent);
  const rangeText = `1 to ${max}${stored.database === "sqlite" ? ". Studio on SQLite keeps less than on PostgreSQL." : "."}`;

  const choices = versionChoices(taxonomies);
  if (!choices.some((c) => c.id === taxonomyVersion)) {
    choices.push({ id: taxonomyVersion, label: `Taxonomy version with the ID ${taxonomyVersion}` });
  }

  const save = async () => {
    setConfirming(false);
    setBusy(true);
    setMessage(null);
    try {
      const input = { enabled, retention_days: retentionDays };
      if (otherTaxonomy) input.taxonomy_version_id = taxonomyVersion;
      if (otherClassifier) {
        input.classifier_llm_id = classifier;
        if (classifier !== 0) input.classifier_sample = sample;
      }
      const forEdges = enabled !== stored.enabled || (enabled && (otherTaxonomy || otherClassifier));
      const res = await apiClient.put("/ledger-settings", input);
      show(res.data.data);
      setMessage({
        severity: "success",
        text: forEdges ? "Saved. Edges get the change with their next configuration push." : "Saved.",
      });
      if (otherTaxonomy || otherClassifier) loadReport();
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
          </Stack>
        </Section>
        <Section
          title="Taxonomy"
          description={`The categories that content is sorted into. ${NEW_TRAFFIC_TEXT}`}
          actions={
            <Link component={RouterLink} to={TAXONOMIES_PATH}>
              Manage taxonomies
            </Link>
          }
          sx={{ mt: 3 }}
        >
          {taxonomyError && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {taxonomyError}
            </Alert>
          )}
          <TextField
            select
            label="Taxonomy version"
            value={taxonomyVersion}
            disabled={busy}
            onChange={(e) => setTaxonomyVersion(e.target.value)}
            sx={{ width: 480, maxWidth: "100%" }}
          >
            {choices.map((c) => (
              <MenuItem key={c.id} value={c.id}>
                {c.label}
              </MenuItem>
            ))}
          </TextField>
        </Section>
        <ClassifierSection
          report={report}
          error={reportError}
          llmId={classifier}
          storedLLMId={stored.classifier_llm_id}
          onLLM={setClassifier}
          percent={percent}
          onPercent={setPercent}
          disabled={busy}
        />
        <PrimaryButton
          sx={{ mt: 3 }}
          onClick={() => (retentionDays < stored.retention_days ? setConfirming(true) : save())}
          disabled={busy || !dirty || !valid || (classifier !== 0 && sample === null)}
        >
          Save
        </PrimaryButton>
      </ContentBox>
      <ConfirmationDialog
        open={confirming}
        title="Shorten the retention?"
        message={`The retention goes from ${days(stored.retention_days)} to ${days(retentionDays)}. Detailed records older than that are deleted and cannot be restored. Whole UTC days are deleted, so it can take up to about a day longer.`}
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
