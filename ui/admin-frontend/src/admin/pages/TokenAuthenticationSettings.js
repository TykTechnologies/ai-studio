import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Autocomplete,
  Box,
  Button,
  Chip,
  CircularProgress,
  FormControlLabel,
  Stack,
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Tooltip,
  Typography,
} from "@mui/material";
import apiClient from "../utils/apiClient";
import { listAll } from "../utils/listAll";
import Section from "../components/common/Section";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import IssuerDialog from "../components/token-auth/IssuerDialog";
import MappingDialog from "../components/token-auth/MappingDialog";
import { listProjects } from "../services/projectsService";
import TrustDomainDialog, { bundleSourceLabel } from "../components/token-auth/TrustDomainDialog";
import { apiErrorText, approvalLabel } from "../components/token-auth/tokenAuthApi";
import { useUnsavedChangesGuard } from "../../components/unsaved-changes";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Settings > Token authentication (TAS-51): the identity providers whose
// access tokens Microgateways accept, the validation defaults, and
// auto-provisioning of Apps for unknown clients. Full administrators, in
// the Enterprise Edition (api/nav.go, routes.js, AdminRoutes.js).

const VALIDATION_FIELDS = ["jwks_cache_ttl_seconds", "jwks_max_stale_seconds", "token_leeway_seconds"];
const PROVISIONING_FIELDS = ["auto_provision_enabled", "require_approval", "system_user_id", "provision_timeout_seconds"];

const pick = (obj, fields) => Object.fromEntries(fields.map((f) => [f, obj[f]]));
const sameFields = (a, b, fields) => fields.every((f) => a[f] === b[f]);
// JSON:API rows from /users and /apps.
const rowsOf = (res) =>
  (res.data?.data || []).map((r) => ({ id: Number(r.id), name: r.attributes?.name || "", email: r.attributes?.email || "" }));

/** The issuer's status for the table: enabled, disabled, or why edges cannot use it. */
export const issuerStatus = (issuer) => {
  if (issuer.status?.problem) return { label: "Unusable", color: "error", detail: issuer.status.problem };
  return issuer.enabled ? { label: "Enabled", color: "success" } : { label: "Disabled", color: "default" };
};

const numberField = (draft, setDraft, field, label, helperText) => (
  <TextField
    type="number"
    label={label}
    value={draft[field]}
    onChange={(e) => setDraft((d) => ({ ...d, [field]: e.target.value === "" ? "" : Number(e.target.value) }))}
    error={draft[field] === ""}
    helperText={draft[field] === "" ? "Enter a number." : helperText}
    sx={{ maxWidth: 360 }}
  />
);

const SectionMessage = ({ message, onClose }) =>
  message ? (
    <Alert severity={message.severity} sx={{ mb: 2 }} onClose={onClose}>
      {message.text}
    </Alert>
  ) : null;

const TokenAuthenticationSettings = () => {
  const [issuers, setIssuers] = useState(null);
  const [settings, setSettings] = useState(null);
  const [mappings, setMappings] = useState(null);
  const [trustDomains, setTrustDomains] = useState(null);
  const [trustDomainsUnavailable, setTrustDomainsUnavailable] = useState(null); // why, or null
  const [users, setUsers] = useState([]);
  const [apps, setApps] = useState([]);
  const [projects, setProjects] = useState([]);
  const [loadError, setLoadError] = useState(null);

  const [validation, setValidation] = useState(null);
  const [provisioning, setProvisioning] = useState(null);
  const [messages, setMessages] = useState({});
  const [busy, setBusy] = useState(false);

  const [editingIssuer, setEditingIssuer] = useState(undefined); // undefined: closed; null: new
  const [editingMapping, setEditingMapping] = useState(undefined);
  const [editingTrustDomain, setEditingTrustDomain] = useState(undefined);
  const [deleting, setDeleting] = useState(null); // { kind, item }
  const [testing, setTesting] = useState(null);

  const say = (section, severity, text) => setMessages((m) => ({ ...m, [section]: text ? { severity, text } : null }));

  const loadIssuers = useCallback(async () => {
    const res = await apiClient.get("/token-auth/issuers");
    setIssuers(res.data?.data || []);
  }, []);
  const loadMappings = useCallback(async () => {
    const res = await apiClient.get("/token-auth/template-mappings");
    setMappings(res.data?.data || []);
  }, []);
  const loadTrustDomains = useCallback(async () => {
    try {
      const res = await apiClient.get("/token-auth/trust-domains");
      setTrustDomains(res.data?.data || []);
      setTrustDomainsUnavailable(null);
    } catch (err) {
      // A build without trust domains: the rest of the page still works.
      if (err?.response?.status !== 503) throw err;
      setTrustDomains([]);
      setTrustDomainsUnavailable(apiErrorText(err, "SPIFFE trust domains are not available in this build"));
    }
  }, []);
  const loadSettings = useCallback(async () => {
    const res = await apiClient.get("/token-auth/settings");
    const s = res.data?.data || {};
    setSettings(s);
    setValidation(pick(s, VALIDATION_FIELDS));
    setProvisioning(pick(s, PROVISIONING_FIELDS));
  }, []);

  useEffect(() => {
    Promise.all([loadIssuers(), loadMappings(), loadSettings(), loadTrustDomains()]).catch((err) =>
      setLoadError(apiErrorText(err, "Failed to load the token authentication settings.")),
    );
    listAll(apiClient, "/users")
      .then((res) => setUsers(rowsOf(res)))
      .catch(() => setUsers([]));
    listAll(apiClient, "/apps")
      .then((res) => setApps(rowsOf(res)))
      .catch(() => setApps([]));
    // Projects a mapping can add its agents to (Enterprise; none otherwise).
    listProjects({ status: "active", page_size: 500 })
      .then((res) => setProjects(res.data))
      .catch(() => setProjects([]));
  }, [loadIssuers, loadMappings, loadSettings, loadTrustDomains]);

  const dirty =
    !!settings &&
    !!validation &&
    (!sameFields(validation, settings, VALIDATION_FIELDS) || !sameFields(provisioning, settings, PROVISIONING_FIELDS));
  useUnsavedChangesGuard(dirty);

  if (loadError) return <Alert severity="error">{loadError}</Alert>;
  if (!issuers || !settings || !mappings || !trustDomains) return <CircularProgress />;

  // Each section saves its own fields over the stored settings.
  const saveSettings = async (section, fields) => {
    // An emptied number field holds "", which the API would reject as a JSON
    // decode error rather than a range message.
    if (Object.values(fields).some((v) => v === "")) {
      say(section, "error", "Enter a number in every field.");
      return;
    }
    setBusy(true);
    say(section, null, null);
    try {
      await apiClient.put("/token-auth/settings", { ...settings, ...fields });
      const res = await apiClient.get("/token-auth/settings");
      const s = res.data?.data || {};
      setSettings(s);
      if (section === "validation") setValidation(pick(s, VALIDATION_FIELDS));
      else setProvisioning(pick(s, PROVISIONING_FIELDS));
      say(section, "success", "Saved. Edges get it on their next configuration push.");
    } catch (err) {
      say(section, "error", apiErrorText(err, "Failed to save the settings."));
    } finally {
      setBusy(false);
    }
  };

  const testIssuer = async (issuer) => {
    setTesting(issuer.id);
    say("issuers", null, null);
    try {
      const res = await apiClient.post(`/token-auth/issuers/${issuer.id}/test`);
      const r = res.data?.data || {};
      if (r.error) say("issuers", "error", `${issuer.name}: ${r.error}`);
      else say("issuers", "success", `${issuer.name}: connected, ${r.key_count} signing key${r.key_count === 1 ? "" : "s"}.`);
    } catch (err) {
      say("issuers", "error", apiErrorText(err, "The connection test failed."));
    } finally {
      setTesting(null);
    }
  };

  const confirmDelete = async () => {
    const { kind, item } = deleting;
    setDeleting(null);
    const section = { issuer: "issuers", trustDomain: "trustDomains" }[kind] || "mappings";
    say(section, null, null);
    try {
      if (kind === "issuer") {
        await apiClient.delete(`/token-auth/issuers/${item.id}`);
        await loadIssuers();
      } else if (kind === "trustDomain") {
        await apiClient.delete(`/token-auth/trust-domains/${item.id}`);
        await loadTrustDomains();
      } else {
        await apiClient.delete(`/token-auth/template-mappings/${item.id}`);
        await loadMappings();
      }
    } catch (err) {
      say(section, "error", apiErrorText(err, "Failed to delete."));
    }
  };

  const appName = (id) => apps.find((a) => a.id === id)?.name || `App ${id}`;
  const systemUser = users.find((u) => u.id === provisioning.system_user_id) || null;

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge">Token authentication</Typography>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Microgateways can accept access tokens (OAuth2 client credentials) from these identity providers instead of
          App keys. Each client is bound to an App; turn token authentication on per LLM, tool, datasource, router or
          plugin endpoint.
        </Typography>

        <Section
          title="Issuers"
          sx={{ mb: 2 }}
          data-testid="token-auth-issuers"
          actions={<Button onClick={() => setEditingIssuer(null)}>Add issuer</Button>}
        >
          <SectionMessage message={messages.issuers} onClose={() => say("issuers", null, null)} />
          {issuers.length === 0 ? (
            <Typography variant="body2" color="text.secondary">
              No issuers yet.
            </Typography>
          ) : (
            <Table size="small" aria-label="Issuers">
              <TableHead>
                <TableRow>
                  <TableCell>Name</TableCell>
                  <TableCell>Issuer</TableCell>
                  <TableCell>Status</TableCell>
                  <TableCell>Used by</TableCell>
                  <TableCell align="right">Actions</TableCell>
                </TableRow>
              </TableHead>
              <TableBody>
                {issuers.map((issuer) => {
                  const st = issuerStatus(issuer);
                  const usedBy = issuer.status?.used_by || [];
                  return (
                    <TableRow key={issuer.id}>
                      <TableCell>{issuer.name}</TableCell>
                      <TableCell sx={{ wordBreak: "break-all" }}>{issuer.issuer_url}</TableCell>
                      <TableCell>
                        <Tooltip title={st.detail || ""}>
                          <Chip size="small" label={st.label} color={st.color} />
                        </Tooltip>
                        {st.detail && (
                          <Typography variant="caption" color="error" display="block">
                            {st.detail}
                          </Typography>
                        )}
                      </TableCell>
                      <TableCell>
                        <Tooltip title={usedBy.join(", ")}>
                          <span>{usedBy.length}</span>
                        </Tooltip>
                      </TableCell>
                      <TableCell align="right" sx={{ whiteSpace: "nowrap" }}>
                        <Button size="small" onClick={() => testIssuer(issuer)} disabled={testing === issuer.id}>
                          {testing === issuer.id ? "Testing…" : "Test connection"}
                        </Button>
                        <Button size="small" onClick={() => setEditingIssuer(issuer)}>
                          Edit
                        </Button>
                        <Button size="small" color="error" onClick={() => setDeleting({ kind: "issuer", item: issuer })}>
                          Delete
                        </Button>
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </Section>

        <Section
          title="SPIFFE trust domains"
          description={trustDomainsUnavailable ? undefined : "Workloads present a SPIFFE SVID from one of these trust domains to authenticate as the Agent their SPIFFE ID is bound to. An endpoint with token authentication on accepts all of them unless it names its accepted issuers; then it refuses SVIDs. X.509-SVIDs also need a Microgateway that asks for client certificates (SPIFFE_X509_ENABLED). Bundles from an endpoint are refreshed like issuer JWKS and kept for the JWKS max staleness when the endpoint is unreachable."}
          sx={{ mb: 2 }}
          data-testid="token-auth-trust-domains"
          actions={trustDomainsUnavailable ? undefined : <Button onClick={() => setEditingTrustDomain(null)}>Add trust domain</Button>}
        >
          <SectionMessage message={messages.trustDomains} onClose={() => say("trustDomains", null, null)} />
          {trustDomainsUnavailable ? (
            <Alert severity="info">{trustDomainsUnavailable}</Alert>
          ) : trustDomains.length === 0 ? (
            <Typography variant="body2" color="text.secondary">
              No trust domains yet.
            </Typography>
          ) : (
            <Table size="small" aria-label="SPIFFE trust domains">
              <TableHead>
                <TableRow>
                  <TableCell>Name</TableCell>
                  <TableCell>Trust domain</TableCell>
                  <TableCell>Bundle source</TableCell>
                  <TableCell>Enabled</TableCell>
                  <TableCell align="right">Actions</TableCell>
                </TableRow>
              </TableHead>
              <TableBody>
                {trustDomains.map((td) => (
                  <TableRow key={td.id}>
                    <TableCell>{td.name}</TableCell>
                    <TableCell sx={{ wordBreak: "break-all" }}>{td.trust_domain}</TableCell>
                    <TableCell>{bundleSourceLabel(td.bundle_source)}</TableCell>
                    <TableCell>
                      <Chip size="small" label={td.enabled ? "Enabled" : "Disabled"} color={td.enabled ? "success" : "default"} />
                    </TableCell>
                    <TableCell align="right" sx={{ whiteSpace: "nowrap" }}>
                      <Button size="small" onClick={() => setEditingTrustDomain(td)}>
                        Edit
                      </Button>
                      <Button size="small" color="error" onClick={() => setDeleting({ kind: "trustDomain", item: td })}>
                        Delete
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Section>

        <Section
          title="Validation defaults"
          description="How edges cache each issuer's signing keys and check token times."
          sx={{ mb: 2 }}
          data-testid="token-auth-validation"
        >
          <SectionMessage message={messages.validation} onClose={() => say("validation", null, null)} />
          <Stack spacing={2}>
            {numberField(validation, setValidation, "jwks_cache_ttl_seconds", "Key cache time (seconds)", "60 to 86400. How long edges keep an issuer's keys before fetching them again.")}
            {numberField(
              validation,
              setValidation,
              "jwks_max_stale_seconds",
              "Maximum stale time (seconds)",
              "At least 60. When an issuer cannot be reached, edges keep using its expired keys this long. Longer rides out identity provider outages; shorter stops accepting tokens signed by a revoked key sooner.",
            )}
            {numberField(validation, setValidation, "token_leeway_seconds", "Clock leeway (seconds)", "0 to 300. Allowed clock difference when checking exp and nbf.")}
            <Box>
              <PrimaryButton onClick={() => saveSettings("validation", validation)} disabled={busy}>
                Save
              </PrimaryButton>
            </Box>
          </Stack>
        </Section>

        <Section
          title="Auto-provisioning"
          description="Create an App for a client that has none, the first time it sends a token, from template Apps chosen by the permissions in the token. While this is off, only clients bound to an App (App > OAuth client) are accepted."
          sx={{ mb: 2 }}
          data-testid="token-auth-provisioning"
        >
          <SectionMessage message={messages.provisioning} onClose={() => say("provisioning", null, null)} />
          <Stack spacing={2}>
            <FormControlLabel
              control={
                <Switch
                  checked={!!provisioning.auto_provision_enabled}
                  onChange={(e) => setProvisioning((p) => ({ ...p, auto_provision_enabled: e.target.checked }))}
                />
              }
              label="Provision Apps for unknown clients"
            />
            {provisioning.auto_provision_enabled ? (
              <>
                <FormControlLabel
                  control={
                    <Switch
                      checked={!!provisioning.require_approval}
                      onChange={(e) => setProvisioning((p) => ({ ...p, require_approval: e.target.checked }))}
                    />
                  }
                  label="Require approval before a provisioned App can be used"
                />
                <Autocomplete
                  options={users}
                  value={systemUser}
                  getOptionLabel={(u) => (u.email ? `${u.name} (${u.email})` : u.name)}
                  isOptionEqualToValue={(a, b) => a.id === b.id}
                  onChange={(_, u) => setProvisioning((p) => ({ ...p, system_user_id: u ? u.id : null }))}
                  sx={{ maxWidth: 480 }}
                  renderInput={(params) => <TextField {...params} label="System user" helperText="Owns the provisioned Apps." />}
                />
                {numberField(provisioning, setProvisioning, "provision_timeout_seconds", "Provisioning timeout (seconds)", "3 to 30. How long an edge waits for AI Studio to provision the App.")}

                <Box data-testid="token-auth-mappings">
                  <Box sx={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: 2, mb: 1 }}>
                    <Box sx={{ minWidth: 0 }}>
                      <Typography variant="headingSmall" component="h3">
                        Template mappings
                      </Typography>
                      <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
                        Decide which App a client gets. The values in the client's token's permissions claim (set on
                        each issuer) are compared with the Permission of each mapping. The new App copies the template
                        Apps of every mapping that matches: all of their LLMs, tools and data sources, and the largest
                        of their budgets. A client that matches no mapping gets no App and is refused. Mappings are
                        saved as soon as you add, edit or remove them.
                      </Typography>
                    </Box>
                    <Button onClick={() => setEditingMapping(null)} sx={{ flexShrink: 0 }}>
                      Add mapping
                    </Button>
                  </Box>
                  <SectionMessage message={messages.mappings} onClose={() => say("mappings", null, null)} />
                  {mappings.length === 0 ? (
                    <Typography variant="body2" color="text.secondary">
                      No template mappings yet. Auto-provisioning needs at least one: map a permission your identity
                      provider grants to clients, such as billing.read, to an App set up as the template for those
                      clients.
                    </Typography>
                  ) : (
                    <Table size="small" aria-label="Template mappings">
                      <TableHead>
                        <TableRow>
                          <TableCell>Permission</TableCell>
                          <TableCell>Template App</TableCell>
                          <TableCell>Description</TableCell>
                          <TableCell>Approval</TableCell>
                          <TableCell align="right">Actions</TableCell>
                        </TableRow>
                      </TableHead>
                      <TableBody>
                        {mappings.map((m) => (
                          <TableRow key={m.id}>
                            <TableCell>{m.permission_tag}</TableCell>
                            <TableCell>{appName(m.template_app_id)}</TableCell>
                            <TableCell>{m.description}</TableCell>
                            <TableCell>{approvalLabel(m.require_approval)}</TableCell>
                            <TableCell align="right" sx={{ whiteSpace: "nowrap" }}>
                              <Button size="small" onClick={() => setEditingMapping(m)}>
                                Edit
                              </Button>
                              <Button size="small" color="error" onClick={() => setDeleting({ kind: "mapping", item: m })}>
                                Remove
                              </Button>
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  )}
                </Box>
              </>
            ) : (
              mappings.length > 0 && (
                <Typography variant="body2" color="text.secondary" data-testid="token-auth-mappings-kept">
                  {mappings.length === 1 ? "1 template mapping is" : `${mappings.length} template mappings are`} kept
                  and used again when auto-provisioning is turned back on.
                </Typography>
              )
            )}
            <Box>
              <PrimaryButton onClick={() => saveSettings("provisioning", provisioning)} disabled={busy}>
                Save
              </PrimaryButton>
            </Box>
          </Stack>
        </Section>
      </ContentBox>

      {editingIssuer !== undefined && (
        <IssuerDialog
          issuer={editingIssuer}
          onClose={() => setEditingIssuer(undefined)}
          onSaved={() => {
            setEditingIssuer(undefined);
            loadIssuers();
          }}
        />
      )}
      {editingTrustDomain !== undefined && (
        <TrustDomainDialog
          trustDomain={editingTrustDomain}
          onClose={() => setEditingTrustDomain(undefined)}
          onSaved={() => {
            setEditingTrustDomain(undefined);
            loadTrustDomains();
          }}
        />
      )}
      {editingMapping !== undefined && (
        <MappingDialog
          mapping={editingMapping}
          apps={apps}
          projects={projects}
          onClose={() => setEditingMapping(undefined)}
          onSaved={() => {
            setEditingMapping(undefined);
            loadMappings();
          }}
        />
      )}
      <ConfirmationDialog
        open={!!deleting}
        title={{ issuer: "Delete issuer", trustDomain: "Delete trust domain" }[deleting?.kind] || "Remove template mapping"}
        message={
          deleting?.kind === "issuer"
            ? `Delete the issuer "${deleting.item.name}"? Tokens from it stop being accepted.`
            : deleting?.kind === "trustDomain"
              ? `Delete the trust domain "${deleting.item.name}"? SVIDs from it stop being accepted.`
              : `Remove the mapping for "${deleting?.item.permission_tag}"?`
        }
        buttonLabel={deleting?.kind === "mapping" ? "Remove" : "Delete"}
        primaryButtonComponent="danger"
        onConfirm={confirmDelete}
        onCancel={() => setDeleting(null)}
      />
    </StyledPaper>
  );
};

export default TokenAuthenticationSettings;
