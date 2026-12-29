import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  IconButton,
  MenuItem,
  Stack,
  Switch,
  TextField,
  Typography,
} from "@mui/material";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutline";
import apiClient from "../../utils/apiClient";
import SecretPicker, { SECRET_REF_PREFIX } from "../common/SecretPicker";
import { useUnsavedChangesGuard } from "../../../components/unsaved-changes";
import useGuardedClose from "./useGuardedClose";
import { apiErrorText } from "./tokenAuthApi";

// Add or edit a token issuer (TAS-51). Request header values are credentials:
// a stored literal comes back as "[redacted]" (SecretPicker shows it as set
// and sends it back unchanged, which keeps it); URL fields also take
// $SECRET/ and $ENV/ references.

const CLAIM_FIELDS = [
  ["tenant_claim", "Tenant claim", "tid"],
  ["client_id_claim", "Client ID claim", "azp"],
  ["subject_claim", "Subject claim", "sub"],
  ["permissions_claim", "Permissions claim", "permissions"],
];

// How the issuer's tokens map to the identity: the adapter (only generic
// for now) and, for a token without an act claim, whether its subject is a
// person (identity contract rule R4).
const ADAPTERS = [
  ["generic", "Generic (OIDC / OAuth 2.0)"],
  ["entra", "Microsoft Entra ID (with Agent ID)"],
];
const SUBJECT_MODES = [
  ["auto", "Automatic", "A person, unless the subject is the client ID or it is a service token of Keycloak, Auth0 or Entra. With another provider, check the sub claim of a service client's token: if it is not the client ID, it counts as a person."],
  ["always", "Always a person", "The subject is a person, also in a service client's token."],
  ["never", "Never a person", "The client acts for itself, also in a token a person signed in for."],
];

// Each row has a key of its own, so React keeps a row's inputs (and the
// SecretPicker's state) with that row when an earlier row is removed.
let lastRowKey = 0;
const row = (name = "", value = "") => ({ key: `row-${++lastRowKey}`, name, value });
const pairs = (map) => Object.entries(map || {}).map(([name, value]) => row(name, value));

// Workload Authorization Grants (TAS-154): how long the tokens issued for
// them may last, in seconds, and the client ID claim they need, as the API
// checks them.
const WAG_TTL = { min: 60, max: 3600, default: 600 };
const WAG_CLIENT_ID_CLAIM = "sub";

/** The dialog's draft for an issuer (null for a new one). */
export const issuerDraft = (issuer) => ({
  name: issuer?.name || "",
  slug: issuer?.slug || "",
  issuer_url: issuer?.issuer_url || "",
  jwks_uri: issuer?.jwks_uri || "",
  audience: issuer?.audience || "",
  allow_any_audience: Boolean(issuer?.allow_any_audience),
  tenant_claim: issuer?.tenant_claim || "",
  client_id_claim: issuer?.client_id_claim || "",
  subject_claim: issuer?.subject_claim || "",
  permissions_claim: issuer?.permissions_claim || "",
  adapter: issuer?.adapter || "generic",
  subject_mode: issuer?.subject_mode || "auto",
  additional_claims: pairs(issuer?.additional_claims),
  request_headers: pairs(issuer?.request_headers),
  ca_bundle: issuer?.ca_bundle || "",
  enabled: issuer ? Boolean(issuer.enabled) : true,
  // ID-JAGs at AI Studio's OAuth server (contract R5): off unless set.
  accept_id_jag: Boolean(issuer?.accept_id_jag),
  // Workload Authorization Grants there: off unless set. A save that left
  // them out would switch them off and end the tokens issued for them.
  accept_wag: Boolean(issuer?.accept_wag),
  wag_token_ttl_seconds: String(issuer?.wag_token_ttl_seconds || WAG_TTL.default),
  // User resolution (contract R12): who a verified subject is in Studio.
  jit_provisioning: Boolean(issuer?.jit_provisioning),
  email_claim: issuer?.email_claim || "",
  name_claim: issuer?.name_claim || "",
  groups_claim: issuer?.groups_claim || "",
  group_mapping: Object.entries(issuer?.group_mapping || {}).map(([name, value]) => row(name, String(value))),
  default_group_id: issuer?.default_group_id ? String(issuer.default_group_id) : "",
});

const validTTL = (v) => /^\d+$/.test(v.trim()) && Number(v) >= WAG_TTL.min && Number(v) <= WAG_TTL.max;

/** Field errors found before the draft is sent; {} when there are none. */
export const validateIssuer = (d) => {
  const errors = {};
  if (!d.name.trim()) errors.name = "A name is required";
  if (!/^[a-z0-9]+(-[a-z0-9]+)*$/.test(d.slug)) errors.slug = "Lowercase letters, digits and single hyphens";
  if (!d.issuer_url.trim()) errors.issuer_url = "The issuer URL is required";
  if (!d.audience.trim() && !d.allow_any_audience)
    errors.audience = "An audience is required, unless you accept tokens for any audience";
  if (d.accept_wag && !validTTL(d.wag_token_ttl_seconds))
    errors.wag_token_ttl_seconds = `A whole number of seconds from ${WAG_TTL.min} to ${WAG_TTL.max}`;
  const headerNames = new Set();
  d.request_headers.forEach((h, i) => {
    const key = h.name.trim().toLowerCase();
    if (!key) errors[`header_${i}`] = "A header name is required";
    else if (headerNames.has(key)) errors[`header_${i}`] = "This header is already set";
    else if (h.value === SECRET_REF_PREFIX) errors[`header_${i}`] = "Choose a secret";
    headerNames.add(key);
  });
  const claimNames = new Set();
  d.additional_claims.forEach((c, i) => {
    const name = c.name.trim();
    if (!name) errors[`claim_${i}`] = "A claim name is required";
    else if (claimNames.has(name)) errors[`claim_${i}`] = "This claim is already set";
    claimNames.add(name);
  });
  const groupValues = new Set();
  d.group_mapping.forEach((g, i) => {
    const name = g.name.trim();
    if (!name) errors[`group_${i}`] = "A claim value is required";
    else if (groupValues.has(name)) errors[`group_${i}`] = "This value is already mapped";
    else if (!g.value) errors[`group_${i}`] = "Choose a team";
    groupValues.add(name);
  });
  if (!d.groups_claim.trim() && (d.group_mapping.length || d.default_group_id))
    errors.groups_claim = "Name the groups claim to map its values to teams";
  return errors;
};

const toMap = (rows) => Object.fromEntries(rows.map((r) => [r.name.trim(), r.value]));

/** The API body for the draft. */
export const issuerBody = (d) => ({
  ...d,
  name: d.name.trim(),
  issuer_url: d.issuer_url.trim(),
  jwks_uri: d.jwks_uri.trim(),
  additional_claims: toMap(d.additional_claims),
  request_headers: toMap(d.request_headers),
  // With grants off the lifetime is not shown, so a wrong one is not sent.
  wag_token_ttl_seconds: validTTL(d.wag_token_ttl_seconds) ? Number(d.wag_token_ttl_seconds) : WAG_TTL.default,
  groups_claim: d.groups_claim.trim(),
  group_mapping: Object.fromEntries(d.group_mapping.map((g) => [g.name.trim(), Number(g.value)])),
  default_group_id: d.default_group_id ? Number(d.default_group_id) : null,
});

const slugOf = (name) =>
  name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

const IssuerDialog = ({ issuer, onClose, onSaved }) => {
  const initial = useMemo(() => issuerDraft(issuer), [issuer]);
  const [draft, setDraft] = useState(initial);
  const [errors, setErrors] = useState({});
  const [apiError, setApiError] = useState(null);
  const [busy, setBusy] = useState(false);
  const [teams, setTeams] = useState([]);
  useEffect(() => {
    apiClient
      .get("/groups", { params: { all: true } })
      .then((res) => setTeams(res.data?.data || []))
      .catch(() => setTeams([]));
  }, []);
  // The error is at the top of a long dialog, the Save button below it.
  const errorRef = useRef(null);
  useEffect(() => {
    if (apiError) errorRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [apiError]);
  const dirty = JSON.stringify(draft) !== JSON.stringify(initial);
  useUnsavedChangesGuard(dirty);
  const [requestClose, closePrompt] = useGuardedClose(dirty, onClose);

  const set = (field, value) => setDraft((d) => ({ ...d, [field]: value }));
  // Grants need the client ID claim sub. Switching them off again brings back
  // the claim the switch replaced, so trying it changes nothing.
  const replacedClaim = useRef(null);
  const setAcceptWAG = (on) => {
    if (on) replacedClaim.current = draft.client_id_claim;
    const claim = on ? WAG_CLIENT_ID_CLAIM : replacedClaim.current ?? draft.client_id_claim;
    setDraft((d) => ({ ...d, accept_wag: on, client_id_claim: claim }));
  };
  const setRow = (field, i, key, value) =>
    setDraft((d) => ({ ...d, [field]: d[field].map((r, j) => (j === i ? { ...r, [key]: value } : r)) }));
  const addRow = (field) => setDraft((d) => ({ ...d, [field]: [...d[field], row()] }));
  const removeRow = (field, i) => setDraft((d) => ({ ...d, [field]: d[field].filter((_, j) => j !== i) }));

  const save = async () => {
    const found = validateIssuer(draft);
    setErrors(found);
    if (Object.keys(found).length) return;
    setBusy(true);
    setApiError(null);
    try {
      const body = issuerBody(draft);
      if (issuer) await apiClient.put(`/token-auth/issuers/${issuer.id}`, body);
      else await apiClient.post("/token-auth/issuers", body);
      onSaved();
    } catch (err) {
      setApiError(apiErrorText(err, "Failed to save the issuer."));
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
    <Dialog open onClose={requestClose} maxWidth="md" fullWidth aria-labelledby="issuer-dialog-title">
      <DialogTitle id="issuer-dialog-title">{issuer ? `Edit issuer: ${issuer.name}` : "Add issuer"}</DialogTitle>
      <DialogContent>
        {apiError && (
          <Alert ref={errorRef} severity="error" sx={{ mb: 2 }}>
            {apiError}
          </Alert>
        )}
        <Stack spacing={2} sx={{ mt: 1 }}>
          {text("name", "Name", {
            onChange: (e) => {
              const name = e.target.value;
              setDraft((d) => ({ ...d, name, slug: !issuer && d.slug === slugOf(d.name) ? slugOf(name) : d.slug }));
            },
          })}
          {text("slug", "Slug", { helperText: "Identifies the issuer in logs and metrics." })}
          {text("issuer_url", "Issuer URL", {
            helperText: "The tokens' iss, https. A $SECRET/NAME or $ENV/NAME reference is resolved by AI Studio.",
          })}
          {text("jwks_uri", "JWKS URI", {
            helperText: "Leave empty to discover it from <issuer>/.well-known/openid-configuration.",
          })}
          {text("audience", "Audience", {
            helperText: "The token's aud must include it: the value your identity provider issues for this gateway.",
          })}
          <Box>
            <FormControlLabel
              control={
                <Switch checked={draft.allow_any_audience} onChange={(e) => set("allow_any_audience", e.target.checked)} />
              }
              label="Accept tokens for any audience"
            />
            {draft.allow_any_audience && (
              <Alert severity="warning" sx={{ mt: 1 }}>
                With no audience set, a token this identity provider issued for any other service is accepted too.
              </Alert>
            )}
          </Box>
          <Box sx={{ display: "grid", gridTemplateColumns: { xs: "1fr", sm: "1fr 1fr" }, gap: 2 }}>
            {CLAIM_FIELDS.map(([field, label, def]) => (
              <TextField
                key={field}
                label={label}
                value={draft[field]}
                placeholder={def}
                onChange={(e) => set(field, e.target.value)}
                disabled={field === "client_id_claim" && draft.accept_wag}
                helperText={
                  field === "client_id_claim" && draft.accept_wag
                    ? `Must be ${WAG_CLIENT_ID_CLAIM} while Workload Authorization Grants are accepted.`
                    : `Default ${def}; dot paths allowed.`
                }
              />
            ))}
          </Box>
          <Box sx={{ display: "grid", gridTemplateColumns: { xs: "1fr", sm: "1fr 1fr" }, gap: 2 }}>
            <TextField
              select
              label="Identity adapter"
              value={draft.adapter}
              onChange={(e) => set("adapter", e.target.value)}
              helperText="How this provider's tokens name the person and the agent."
            >
              {ADAPTERS.map(([value, label]) => (
                <MenuItem key={value} value={value}>
                  {label}
                </MenuItem>
              ))}
            </TextField>
            <TextField
              select
              label="Subject mode"
              value={draft.subject_mode}
              onChange={(e) => set("subject_mode", e.target.value)}
              disabled={draft.adapter === "entra"}
              helperText={
                draft.adapter === "entra"
                  ? "Not used with the Entra adapter, which reads this from Entra's own claims."
                  : `For tokens without an act claim. ${SUBJECT_MODES.find(([value]) => value === draft.subject_mode)?.[2] || ""}`
              }
            >
              {SUBJECT_MODES.map(([value, label]) => (
                <MenuItem key={value} value={value}>
                  {label}
                </MenuItem>
              ))}
            </TextField>
          </Box>
          {draft.adapter === "entra" && (
            <Alert severity="info">
              Required for Entra agents: in Microsoft Entra ID, add idtyp, xms_act_fct, xms_sub_fct and xms_par_app_azp to the
              optional access token claims of the API&apos;s app registration. When an agent has an Entra agent ID binding, the
              gateway refuses its tokens for a user when they lack the claims that identify the agent.
            </Alert>
          )}

          <Box>
            <Typography variant="body2" sx={{ mb: 1 }}>
              Additional claims (must match exactly)
            </Typography>
            {draft.additional_claims.map((c, i) => (
              <Stack direction="row" spacing={1} key={c.key} sx={{ mb: 1 }} alignItems="flex-start">
                <TextField
                  size="small"
                  label="Claim"
                  value={c.name}
                  onChange={(e) => setRow("additional_claims", i, "name", e.target.value)}
                  error={!!errors[`claim_${i}`]}
                  helperText={errors[`claim_${i}`]}
                />
                <TextField size="small" label="Value" value={c.value} onChange={(e) => setRow("additional_claims", i, "value", e.target.value)} />
                <IconButton aria-label={`Remove claim ${c.name || i + 1}`} onClick={() => removeRow("additional_claims", i)}>
                  <DeleteOutlineIcon />
                </IconButton>
              </Stack>
            ))}
            <Button size="small" onClick={() => addRow("additional_claims")}>
              Add claim
            </Button>
          </Box>

          <Box>
            <Typography variant="body2" sx={{ mb: 1 }}>
              Request headers (sent with discovery and JWKS requests)
            </Typography>
            {draft.request_headers.map((h, i) => (
              <Stack direction="row" spacing={1} key={h.key} sx={{ mb: 2 }} alignItems="flex-start">
                <TextField
                  size="small"
                  label="Header"
                  value={h.name}
                  onChange={(e) => setRow("request_headers", i, "name", e.target.value)}
                  error={!!errors[`header_${i}`]}
                  helperText={errors[`header_${i}`]}
                />
                <Box sx={{ flex: 1 }}>
                  <SecretPicker
                    id={`issuer-header-${i}`}
                    label={`Value of ${h.name || "the header"}`}
                    value={h.value}
                    onChange={(v) => setRow("request_headers", i, "value", v)}
                  />
                </Box>
                <IconButton aria-label={`Remove header ${h.name || i + 1}`} onClick={() => removeRow("request_headers", i)}>
                  <DeleteOutlineIcon />
                </IconButton>
              </Stack>
            ))}
            <Button size="small" onClick={() => addRow("request_headers")}>
              Add header
            </Button>
          </Box>

          <Box data-testid="issuer-user-resolution">
            <Typography variant="subtitle2" sx={{ mb: 1 }}>
              People signed in through this provider
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
              A token that names a person acts as the AI Studio user linked to its subject (a user's External identities). The
              email never decides who the person is.
            </Typography>
            <FormControlLabel
              control={
                <Switch checked={draft.jit_provisioning} onChange={(e) => set("jit_provisioning", e.target.checked)} />
              }
              label="Create a user on first request (just-in-time provisioning)"
            />
            <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
              Off: a person with no linked user is refused (subject_not_provisioned).
            </Typography>
            <Box sx={{ display: "grid", gridTemplateColumns: { xs: "1fr", sm: "1fr 1fr 1fr" }, gap: 2 }}>
              <TextField
                label="Email claim"
                value={draft.email_claim}
                placeholder="email"
                onChange={(e) => set("email_claim", e.target.value)}
                helperText="A new user's email. Default email."
              />
              <TextField
                label="Name claim"
                value={draft.name_claim}
                placeholder="name"
                onChange={(e) => set("name_claim", e.target.value)}
                helperText="A new user's name. Default name."
              />
              {text("groups_claim", "Groups claim", {
                placeholder: "groups",
                helperText: errors.groups_claim || "Set to keep users' teams in step with the provider, as at SSO login.",
              })}
            </Box>
            {draft.groups_claim.trim() && (
              <Box sx={{ mt: 2 }}>
                <Typography variant="body2" sx={{ mb: 1 }}>
                  Group mapping (claim value to team). Microgateways use a change after the next configuration push.
                </Typography>
                {draft.group_mapping.map((g, i) => (
                  <Stack direction="row" spacing={1} key={g.key} sx={{ mb: 1 }} alignItems="flex-start">
                    <TextField
                      size="small"
                      label="Claim value"
                      value={g.name}
                      onChange={(e) => setRow("group_mapping", i, "name", e.target.value)}
                      error={!!errors[`group_${i}`]}
                      helperText={errors[`group_${i}`]}
                    />
                    <TextField
                      select
                      size="small"
                      label="Team"
                      value={g.value}
                      onChange={(e) => setRow("group_mapping", i, "value", e.target.value)}
                      sx={{ minWidth: 200 }}
                    >
                      {teams.map((t) => (
                        <MenuItem key={t.id} value={String(t.id)}>
                          {t.attributes?.name}
                        </MenuItem>
                      ))}
                    </TextField>
                    <IconButton aria-label={`Remove mapping ${g.name || i + 1}`} onClick={() => removeRow("group_mapping", i)}>
                      <DeleteOutlineIcon />
                    </IconButton>
                  </Stack>
                ))}
                <Button size="small" onClick={() => addRow("group_mapping")}>
                  Add mapping
                </Button>
                <TextField
                  select
                  label="Default team"
                  value={draft.default_group_id}
                  onChange={(e) => set("default_group_id", e.target.value)}
                  helperText="When no value maps. Every user also keeps the Default team."
                  fullWidth
                  sx={{ mt: 2 }}
                >
                  <MenuItem value="">None</MenuItem>
                  {teams.map((t) => (
                    <MenuItem key={t.id} value={String(t.id)}>
                      {t.attributes?.name}
                    </MenuItem>
                  ))}
                </TextField>
              </Box>
            )}
          </Box>

          <Box data-testid="issuer-id-jag">
            <FormControlLabel
              control={<Switch checked={draft.accept_id_jag} onChange={(e) => set("accept_id_jag", e.target.checked)} />}
              label="Accept ID-JAGs at AI Studio's OAuth server"
            />
            <Typography variant="body2" color="text.secondary">
              An MCP client bound to an Agent App can trade this provider's Identity Assertion JWT Authorization Grant for an
              AI Studio access token for that Agent, acting for the person it names (the jwt-bearer grant).
            </Typography>
          </Box>

          <Box data-testid="issuer-wag">
            <FormControlLabel
              control={<Switch checked={draft.accept_wag} onChange={(e) => setAcceptWAG(e.target.checked)} />}
              label="Accept Workload Authorization Grants (preview)"
            />
            <Typography variant="body2" color="text.secondary">
              An agent this provider vouches for can trade its grant for a short-lived AI Studio access token for LLM
              endpoints. Each new agent waits until an administrator approves it.
            </Typography>
            {draft.accept_wag && (
              <Stack spacing={2} sx={{ mt: 2 }}>
                <Alert severity="warning">
                  Agents already approved for this issuer can use grants at once. Review its client bindings before you
                  save.
                </Alert>
                <Alert severity="info">
                  AI Studio must know that an agent belongs to your organisation. If the provider also serves others, add
                  the tenant claim ({draft.tenant_claim.trim() || "tid"}) with your tenant&apos;s value to the additional
                  claims. If it serves only your organisation, set the tenant claim to iss. The client ID claim is set to{" "}
                  {WAG_CLIENT_ID_CLAIM}, which names the agent.
                </Alert>
                {text("wag_token_ttl_seconds", "Token lifetime (seconds)", {
                  inputProps: { inputMode: "numeric" },
                  helperText: `How long an access token issued for a grant lasts: ${WAG_TTL.min} to ${WAG_TTL.max}, default ${WAG_TTL.default}.`,
                })}
              </Stack>
            )}
          </Box>

          {text("ca_bundle", "CA bundle (PEM)", {
            multiline: true,
            minRows: 3,
            helperText: "Optional: certificates trusted for the issuer's endpoints, e.g. an on-premises identity provider.",
          })}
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

export default IssuerDialog;
