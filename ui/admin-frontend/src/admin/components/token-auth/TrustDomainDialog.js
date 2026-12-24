import React, { useMemo, useState } from "react";
import {
  Alert,
  Autocomplete,
  Button,
  Chip,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  MenuItem,
  Stack,
  Switch,
  TextField,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { useUnsavedChangesGuard } from "../../../components/unsaved-changes";
import useGuardedClose from "./useGuardedClose";
import { apiErrorText } from "./tokenAuthApi";

// Add or edit a SPIFFE trust domain: workloads present a JWT-SVID signed by
// a key in the trust domain's bundle, either stored here (static) or fetched
// from the trust domain's bundle endpoint (https_web).

export const BUNDLE_SOURCES = [
  ["static", "Static bundle"],
  ["https_web", "Bundle endpoint (https_web)"],
];

export const bundleSourceLabel = (source) => BUNDLE_SOURCES.find(([value]) => value === source)?.[1] || source;

/** The dialog's draft for a trust domain (null for a new one). */
export const trustDomainDraft = (td) => ({
  name: td?.name || "",
  trust_domain: td?.trust_domain || "",
  audiences: td?.audiences || [],
  bundle_source: td?.bundle_source || "static",
  static_bundle: td?.static_bundle || "",
  bundle_endpoint_url: td?.bundle_endpoint_url || "",
  ca_bundle: td?.ca_bundle || "",
  enabled: td ? Boolean(td.enabled) : true,
});

/** Field errors found before the draft is sent; {} when there are none. */
export const validateTrustDomain = (d) => {
  const errors = {};
  if (!d.name.trim()) errors.name = "A name is required";
  const domain = d.trust_domain.trim();
  if (!domain) errors.trust_domain = "A trust domain is required";
  else if (domain.toLowerCase().startsWith("spiffe://")) errors.trust_domain = "Leave out the spiffe:// prefix, e.g. example.org";
  else if (domain.includes("/")) errors.trust_domain = "A trust domain has no slash, e.g. example.org";
  if (!d.audiences.some((a) => a.trim())) errors.audiences = "Add at least one audience";
  if (d.bundle_source === "static") {
    if (!d.static_bundle.trim()) errors.static_bundle = "Paste the trust domain's bundle (JWKS JSON)";
    else {
      try {
        JSON.parse(d.static_bundle);
      } catch {
        errors.static_bundle = "The bundle is not valid JSON";
      }
    }
  } else if (!d.bundle_endpoint_url.trim().startsWith("https://")) {
    errors.bundle_endpoint_url = "The bundle endpoint URL must start with https://";
  }
  return errors;
};

/** The API body for the draft: only the chosen bundle source's fields are set. */
export const trustDomainBody = (d) => {
  const isStatic = d.bundle_source === "static";
  return {
    name: d.name.trim(),
    trust_domain: d.trust_domain.trim(),
    audiences: d.audiences.map((a) => a.trim()).filter(Boolean),
    bundle_source: d.bundle_source,
    static_bundle: isStatic ? d.static_bundle : "",
    bundle_endpoint_url: isStatic ? "" : d.bundle_endpoint_url.trim(),
    ca_bundle: isStatic ? "" : d.ca_bundle,
    enabled: d.enabled,
  };
};

const TrustDomainDialog = ({ trustDomain, onClose, onSaved }) => {
  const initial = useMemo(() => trustDomainDraft(trustDomain), [trustDomain]);
  const [draft, setDraft] = useState(initial);
  const [errors, setErrors] = useState({});
  const [apiError, setApiError] = useState(null);
  const [busy, setBusy] = useState(false);
  const dirty = JSON.stringify(draft) !== JSON.stringify(initial);
  useUnsavedChangesGuard(dirty);
  const [requestClose, closePrompt] = useGuardedClose(dirty, onClose);

  const set = (field, value) => setDraft((d) => ({ ...d, [field]: value }));

  const save = async () => {
    const found = validateTrustDomain(draft);
    setErrors(found);
    if (Object.keys(found).length) return;
    setBusy(true);
    setApiError(null);
    try {
      const body = trustDomainBody(draft);
      if (trustDomain) await apiClient.put(`/token-auth/trust-domains/${trustDomain.id}`, body);
      else await apiClient.post("/token-auth/trust-domains", body);
      onSaved();
    } catch (err) {
      setApiError(apiErrorText(err, "Failed to save the trust domain."));
      setBusy(false);
    }
  };

  const text = (field, label, props = {}) => (
    <TextField
      label={label}
      value={draft[field]}
      onChange={(e) => set(field, e.target.value)}
      error={!!errors[field]}
      fullWidth
      {...props}
      helperText={errors[field] || props.helperText}
    />
  );

  return (
    <Dialog open onClose={requestClose} maxWidth="md" fullWidth aria-labelledby="trust-domain-dialog-title">
      <DialogTitle id="trust-domain-dialog-title">
        {trustDomain ? `Edit trust domain: ${trustDomain.name}` : "Add trust domain"}
      </DialogTitle>
      <DialogContent>
        {apiError && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {apiError}
          </Alert>
        )}
        <Stack spacing={2} sx={{ mt: 1 }}>
          {text("name", "Name")}
          {text("trust_domain", "Trust domain", {
            placeholder: "example.org",
            helperText: "Without the spiffe:// prefix, e.g. example.org.",
          })}
          <Autocomplete
            multiple
            freeSolo
            autoSelect
            options={[]}
            value={draft.audiences}
            onChange={(_, value) => set("audiences", value.map((v) => v.trim()).filter(Boolean))}
            renderTags={(value, getTagProps) =>
              value.map((option, index) => {
                const { key, ...tagProps } = getTagProps({ index });
                return <Chip key={key} variant="outlined" label={option} size="small" {...tagProps} />;
              })
            }
            renderInput={(params) => (
              <TextField
                {...params}
                label="Audiences"
                error={!!errors.audiences}
                helperText={errors.audiences || "A JWT-SVID's aud must include one of these; an X.509-SVID has none. Press Enter to add."}
              />
            )}
          />
          {text("bundle_source", "Bundle source", {
            select: true,
            helperText: "Where the trust domain's signing keys come from.",
            children: BUNDLE_SOURCES.map(([value, label]) => (
              <MenuItem key={value} value={value}>
                {label}
              </MenuItem>
            )),
          })}
          {draft.bundle_source === "static"
            ? text("static_bundle", "Static bundle", {
                multiline: true,
                minRows: 6,
                helperText: "The trust domain's SPIFFE bundle, a JWKS JSON document.",
              })
            : (
              <>
                {text("bundle_endpoint_url", "Bundle endpoint URL", {
                  placeholder: "https://spire.example.org/bundle",
                  helperText: "https. The SPIFFE bundle endpoint (https_web profile).",
                })}
                {text("ca_bundle", "CA bundle (PEM)", {
                  multiline: true,
                  minRows: 3,
                  helperText: "Optional: certificates trusted for the bundle endpoint.",
                })}
              </>
            )}
          <FormControlLabel control={<Switch checked={draft.enabled} onChange={(e) => set("enabled", e.target.checked)} />} label="Enabled" />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={requestClose} disabled={busy}>
          Cancel
        </Button>
        <Button variant="contained" onClick={save} disabled={busy}>
          Save
        </Button>
      </DialogActions>
      {closePrompt}
    </Dialog>
  );
};

export default TrustDomainDialog;
