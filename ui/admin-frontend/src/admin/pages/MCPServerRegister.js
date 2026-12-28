import React, { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  Alert,
  Autocomplete,
  Box,
  Checkbox,
  Chip,
  CircularProgress,
  FormControlLabel,
  Grid,
  MenuItem,
  Radio,
  RadioGroup,
  Step,
  StepLabel,
  Stepper,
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
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import RelationshipPicker from "../components/common/relationship-picker";
import { TitleBox, ContentBox, PrimaryButton, SecondaryLinkButton, SecondaryOutlineButton } from "../styles/sharedStyles";
import { apiErrorDetail, preStyle } from "./webhookShared";
import { TykUpsell, TykDisabledNotice, productName, tykSupports } from "./tykShared";
import { AcceptUpstreamAudiences, UpstreamIdentityFields, ToolOverridesFields, buildUpstreamIdentity, initialUpstream, upstreamIdentityProblem } from "./MCPUpstreamIdentity";
import { TOOL_VS_MCP_SERVER } from "../components/tools/toolsVsMcpServers";
import AllowInternalHostSwitch from "../components/common/AllowInternalHostSwitch";
import WorkspaceSelect from "../components/workspaces/WorkspaceSelect";
import { workspaceFieldError } from "../components/workspaces/workspaceFields";
import { P } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";

const STEPS = ["Connection and kind", "Proxy details", "Access and governance", "Review and create"];

const slugify = (s) =>
  (s || "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

const parseList = (s) =>
  (s || "")
    .split(/[,\n]/)
    .map((v) => v.trim())
    .filter(Boolean);

// selectedTools is the allow-list the wizard sends: ticked discovered tools
// plus any names typed by hand, de-duplicated. Empty means every tool.
export const selectedTools = (f) => (f.tool_access === "selected" ? [...new Set([...(f.allowed_tools || []), ...parseList(f.manual_tools)])] : []);

/**
 * buildPayload turns the wizard state into the register request. It is
 * exported so the test can assert the exact body without driving every field.
 * discovered is the tool list a finished discovery returned: AI Studio keeps
 * it as the server's known tools, since a proxy that allows every tool names
 * none in its definition.
 */
export const buildPayload = (f, discovered, connection) => {
  const body = {
    connection_id: Number(f.connection_id),
    kind: f.kind,
    name: f.name,
    listen_path: f.listen_path,
    consumer_auth: f.consumer_auth,
    gateway_tags: f.gateway_tags,
    confirm_no_gateway_tags: f.confirm_no_gateway_tags,
    description: f.description,
    long_description: f.long_description,
    tags: parseList(f.tags),
    publish: f.publish,
    tool_catalogue_ids: (f.tool_catalogues || []).map((c) => Number(c.id)),
  };
  if (f.privacy_score !== "") body.privacy_score = Number(f.privacy_score);
  if (f.kind === "remote") {
    body.upstream_url = f.upstream_url;
    if (f.upstream_auth_token) {
      body.upstream_auth_header_name = f.upstream_auth_header_name || "Authorization";
      body.upstream_auth_token = f.upstream_auth_token;
    }
    body.allowed_tools = selectedTools(f);
    if (discovered && discovered.length > 0) {
      body.discovered_tools = discovered.map((t) => ({ name: t.name, title: t.title, description: t.description }));
    }
    // Stored on the server; sent only when on (administrators only, w4e).
    if (f.allow_internal_host) body.allow_internal_host = true;
  } else {
    body.source_api_id = f.source_api_id;
    body.primitives = f.primitives
      .filter((p) => p.selected)
      .map((p) => ({ operation_id: p.operation_id, method: p.method, path: p.path, name: p.name, description: p.description }));
  }
  if (f.consumer_auth === "oauth21") {
    body.authorization_servers = parseList(f.authorization_servers);
    body.scopes_supported = parseList(f.scopes_supported);
    if (f.token_audience.trim()) body.token_audience = f.token_audience.trim();
    if (f.jwt_policy_id.trim()) body.jwt_policy_id = f.jwt_policy_id.trim();
  }
  if (f.consumer_auth === "keyless") body.confirm_keyless = f.confirm_keyless;
  // Enterprise: the Workspace the server lands in; omitted, the landing rule
  // applies (Workspaces D5).
  if (f.workspace_id !== null && f.workspace_id !== undefined && f.workspace_id !== "") body.workspace_id = Number(f.workspace_id);
  // Token exchange and tool overrides (Tyk 5.17 options only when the
  // connection supports them).
  Object.assign(body, buildUpstreamIdentity(f, connection));
  const overrides = parseOverrides(f.gateway_overrides);
  if (overrides.value) body.gateway_overrides = overrides.value;
  return body;
};

/**
 * parseOverrides reads the "Advanced: x-tyk-api-gateway overrides" field, a
 * JSON merge-patch (RFC 7396) of x-tyk-api-gateway. Empty means none; the
 * result carries an error message when the text is not a JSON object.
 */
export const parseOverrides = (text) => {
  const t = (text || "").trim();
  if (!t) return { value: null, error: null };
  let v;
  try {
    v = JSON.parse(t);
  } catch (e) {
    return { value: null, error: `The x-tyk-api-gateway overrides are not valid JSON: ${e.message}` };
  }
  if (v === null || typeof v !== "object" || Array.isArray(v)) {
    return { value: null, error: "The x-tyk-api-gateway overrides must be a JSON object (a merge-patch of x-tyk-api-gateway)." };
  }
  return { value: Object.keys(v).length > 0 ? v : null, error: null };
};

const initialForm = {
  connection_id: "",
  kind: "remote",
  name: "",
  listen_path: "",
  upstream_url: "",
  upstream_auth_header_name: "Authorization",
  upstream_auth_token: "",
  // Lets tool discovery reach the upstream on an internal address
  // (administrators only, w4e).
  allow_internal_host: false,
  tool_access: "all",
  allowed_tools: [],
  manual_tools: "",
  source_api_id: "",
  primitives: [],
  consumer_auth: "auth_token",
  authorization_servers: "",
  scopes_supported: "",
  token_audience: "",
  jwt_policy_id: "",
  confirm_keyless: false,
  gateway_tags: [],
  confirm_no_gateway_tags: false,
  description: "",
  long_description: "",
  tags: "",
  privacy_score: "",
  publish: false,
  tool_catalogues: [],
  workspace_id: null, // Enterprise: the Workspace the server is created in
  // Advanced: a JSON merge-patch of x-tyk-api-gateway, for settings the
  // wizard does not model.
  gateway_overrides: "",
  // Upstream identity: token exchange (step 2) and remote tool overrides.
  upstream: initialUpstream,
  tool_overrides: [],
};

/**
 * ToolAccess lets the administrator allow every upstream tool or pick an
 * allow-list, from the server's own tools/list when discovery works and by
 * typing names when it does not.
 */
const ToolAccess = ({ form, discovery, onDiscover, onAccessChange, onToggle, onManualChange }) => {
  const discovered = discovery.status === "done";
  const selecting = form.tool_access === "selected";
  const offered = new Set((discovery.tools || []).map((t) => t.name));
  const unknown = discovered ? form.allowed_tools.filter((t) => !offered.has(t)) : [];
  const allTicked = discovered && discovery.tools.length > 0 && discovery.tools.every((t) => form.allowed_tools.includes(t.name));

  return (
    <Box data-testid="tool-access">
      <Typography variant="subtitle2">Tools</Typography>
      <Box sx={{ display: "flex", alignItems: "center", gap: 2, my: 1, flexWrap: "wrap" }}>
        <SecondaryOutlineButton onClick={onDiscover} disabled={!form.upstream_url.trim() || discovery.status === "loading"} data-testid="discover-tools">
          {discovered ? "Refresh tools" : "Discover tools"}
        </SecondaryOutlineButton>
        {discovery.status === "loading" && <CircularProgress size={20} />}
        {discovered && (
          <Typography variant="body2" color="text.secondary" data-testid="discovery-summary">
            {discovery.tools.length} tool{discovery.tools.length === 1 ? "" : "s"} offered by {discovery.serverName || discovery.endpoint}
            {discovery.truncated ? " (list truncated)" : ""}
          </Typography>
        )}
        {discovery.status === "idle" && (
          <Typography variant="body2" color="text.secondary">
            AI Studio asks the upstream for its tool list, using the auth header above.
          </Typography>
        )}
      </Box>
      {discovery.status === "error" && (
        <Alert severity="warning" sx={{ mb: 1 }} data-testid="discovery-error">
          {discovery.error} You can still type the tool names.
        </Alert>
      )}
      <RadioGroup row value={form.tool_access} onChange={onAccessChange}>
        <FormControlLabel value="all" control={<Radio inputProps={{ "data-testid": "tools-all" }} />} label="Allow every tool the server offers" />
        <FormControlLabel value="selected" control={<Radio inputProps={{ "data-testid": "tools-selected" }} />} label="Only the tools I select" />
      </RadioGroup>
      <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 1 }}>
        {selecting ? "The gateway blocks every other tool, including tools the server adds later." : "Tools the server adds later are allowed too."}
      </Typography>
      {discovered && (discovery.tools.length > 0 || (selecting && unknown.length > 0)) && (
        <Table size="small" data-testid="discovered-tools">
          <TableHead>
            <TableRow>
              {selecting && (
                <TableCell padding="checkbox">
                  <Checkbox
                    checked={allTicked}
                    indeterminate={!allTicked && form.allowed_tools.some((t) => offered.has(t))}
                    onChange={(e) => discovery.tools.forEach((t) => onToggle(t.name, e.target.checked))}
                    inputProps={{ "aria-label": "Select all tools", "data-testid": "tool-all" }}
                  />
                </TableCell>
              )}
              <TableCell>Tool</TableCell>
              <TableCell>Description</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {discovery.tools.map((t) => (
              <TableRow key={t.name}>
                {selecting && (
                  <TableCell padding="checkbox">
                    <Checkbox checked={form.allowed_tools.includes(t.name)} onChange={(e) => onToggle(t.name, e.target.checked)} inputProps={{ "aria-label": `Allow ${t.name}`, "data-testid": `tool-${t.name}` }} />
                  </TableCell>
                )}
                <TableCell>
                  <code>{t.name}</code>
                  {t.title && (
                    <Typography variant="caption" display="block" color="text.secondary">
                      {t.title}
                    </Typography>
                  )}
                </TableCell>
                <TableCell>
                  <Typography variant="body2">{t.description}</Typography>
                </TableCell>
              </TableRow>
            ))}
            {selecting &&
              unknown.map((name) => (
                <TableRow key={`unknown-${name}`} data-testid={`unknown-tool-${name}`}>
                  <TableCell padding="checkbox">
                    <Checkbox checked onChange={() => onToggle(name, false)} inputProps={{ "aria-label": `Allow ${name}` }} />
                  </TableCell>
                  <TableCell>
                    <code>{name}</code>
                  </TableCell>
                  <TableCell>
                    <Chip size="small" color="warning" label="Not offered by this server; check the spelling" />
                  </TableCell>
                </TableRow>
              ))}
          </TableBody>
        </Table>
      )}
      {discovered && discovery.tools.length === 0 && <Typography variant="body2">The server reported no tools.</Typography>}
      {selecting && !discovered && (
        <TextField
          fullWidth
          label="Allowed tools (comma separated)"
          value={form.manual_tools}
          onChange={onManualChange}
          inputProps={{ "data-testid": "allowed-tools" }}
          helperText="Discover the server's tools to pick from its list instead of typing names."
        />
      )}
    </Box>
  );
};

const MCPServerRegister = () => {
  const navigate = useNavigate();
  const [status, setStatus] = useState(null);
  const [connections, setConnections] = useState([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState(null);
  const [step, setStep] = useState(0);
  const { isFullAdmin } = usePermissions();
  const [form, setForm] = useState(initialForm);
  const [tagOptions, setTagOptions] = useState([]);
  const [sourceAPIs, setSourceAPIs] = useState([]);
  const [catalogues, setCatalogues] = useState([]);
  const [opsLoading, setOpsLoading] = useState(false);
  const [preview, setPreview] = useState(null);
  // Whether the administrator accepts the audiences that the preview lists.
  const [accepted, setAccepted] = useState(false);
  const audiences = preview?.upstream_audiences || [];
  const [busy, setBusy] = useState(false);
  // Tool discovery for remote servers: Studio asks the upstream for its
  // tools/list. It goes stale when the URL or credential changes.
  const [discovery, setDiscovery] = useState({ status: "idle" });
  const discoveredTools = discovery.status === "done" ? discovery.tools : undefined;
  const [workspaceError, setWorkspaceError] = useState("");
  const setWorkspace = useCallback((ws) => {
    setForm((f) => ({ ...f, workspace_id: ws }));
    setWorkspaceError("");
  }, []);
  // A Workspace error belongs to the field on the first step.
  const showWorkspaceError = (err) => {
    const wsError = workspaceFieldError(err);
    if (!wsError) return false;
    setWorkspaceError(wsError);
    setError(wsError);
    setStep(0);
    return true;
  };

  const set = (k) => (e) => setForm((f) => ({ ...f, [k]: e?.target?.type === "checkbox" ? e.target.checked : e.target.value }));

  useEffect(() => {
    const load = async () => {
      try {
        const st = await apiClient.get("/tyk-mcp/status");
        setStatus(st.data);
        if (st.data?.available && st.data?.enabled) {
          const conns = await apiClient.get("/tyk-connections");
          setConnections((conns.data || []).filter((c) => c.status === "active" && c.effective_mode === "full"));
          try {
            const cats = await apiClient.get("/tool-catalogues", { params: { all: true } });
            const rows = Array.isArray(cats.data) ? cats.data : cats.data?.data || [];
            setCatalogues(rows.map((c) => ({ id: Number(c.id), name: c.attributes?.name ?? c.name ?? `Catalog ${c.id}` })));
          } catch {
            setCatalogues([]);
          }
        }
      } catch (err) {
        setError(apiErrorDetail(err, "Failed to load"));
      } finally {
        setLoading(false);
      }
    };
    load();
  }, []);

  const connection = useMemo(() => connections.find((c) => String(c.id) === String(form.connection_id)), [connections, form.connection_id]);
  const restSupported = tykSupports(connection, "rest_to_mcp_supported");
  // "Dashboard" or "Gateway": what the chosen connection talks to. A Tyk
  // OSS Gateway connection has no Dashboard.
  const product = productName(connection?.kind);

  // Deployment targets and source APIs follow the chosen connection.
  useEffect(() => {
    if (!form.connection_id) return;
    let cancelled = false;
    (async () => {
      try {
        const tags = await apiClient.get(`/tyk-connections/${form.connection_id}/gateway-tags`);
        if (!cancelled) setTagOptions(tags.data || []);
      } catch {
        if (!cancelled) setTagOptions([]);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [form.connection_id]);

  useEffect(() => {
    if (!form.connection_id || form.kind !== "rest_to_mcp") return;
    let cancelled = false;
    (async () => {
      try {
        const apis = await apiClient.get(`/tyk-connections/${form.connection_id}/apis`);
        if (!cancelled) setSourceAPIs(apis.data || []);
      } catch (err) {
        if (!cancelled) setError(apiErrorDetail(err, "Failed to list the connection's APIs"));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [form.connection_id, form.kind]);

  const loadOperations = useCallback(
    async (apiId) => {
      setOpsLoading(true);
      try {
        const ops = await apiClient.get(`/tyk-connections/${form.connection_id}/apis/${encodeURIComponent(apiId)}/operations`);
        setForm((f) => ({
          ...f,
          source_api_id: apiId,
          primitives: (ops.data || []).map((op) => ({
            ...op,
            selected: false,
            name: op.operation_id || `${op.method.toLowerCase()}_${op.path.replace(/[^a-zA-Z0-9]+/g, "_").replace(/^_+|_+$/g, "")}`,
            description: op.summary || "",
          })),
        }));
      } catch (err) {
        setError(apiErrorDetail(err, "Failed to list operations"));
      } finally {
        setOpsLoading(false);
      }
    },
    [form.connection_id]
  );

  // Editing what discovery was based on drops the discovered list; ticked
  // names move to the typed list so nothing is lost.
  const setUpstream = (k) => (e) => {
    const value = e.target.value;
    setForm((f) => ({
      ...f,
      [k]: value,
      allowed_tools: [],
      manual_tools: discovery.status === "done" ? [...parseList(f.manual_tools), ...f.allowed_tools].join(", ") : f.manual_tools,
    }));
    if (discovery.status !== "idle") setDiscovery({ status: "idle" });
  };

  const discoverTools = async () => {
    setDiscovery({ status: "loading" });
    try {
      const res = await apiClient.post("/mcp-servers/discover-tools", {
        upstream_url: form.upstream_url,
        upstream_auth_header_name: form.upstream_auth_header_name,
        upstream_auth_token: form.upstream_auth_token,
        // Sent only when on: the API refuses it from anyone but an administrator.
        ...(form.allow_internal_host && { allow_internal_host: true }),
      });
      const tools = res.data?.tools || [];
      setDiscovery({ status: "done", tools, serverName: res.data?.server_name, endpoint: res.data?.endpoint, truncated: res.data?.truncated });
      // Typed names join the selection; those the server does not offer are flagged.
      setForm((f) => ({ ...f, allowed_tools: [...new Set([...f.allowed_tools, ...parseList(f.manual_tools)])], manual_tools: "" }));
    } catch (err) {
      setDiscovery({ status: "error", error: apiErrorDetail(err, "Could not list the server's tools") });
    }
  };

  const setToolAccess = (e) => {
    const value = e.target.value;
    setForm((f) => ({ ...f, tool_access: value }));
    if (value === "selected" && discovery.status === "idle" && form.upstream_url.trim()) discoverTools();
  };

  const toggleTool = (name, on) =>
    setForm((f) => ({ ...f, allowed_tools: on ? [...new Set([...f.allowed_tools, name])] : f.allowed_tools.filter((t) => t !== name) }));

  const validateStep = () => {
    switch (step) {
      case 0:
        if (!form.connection_id) return "Choose a connection.";
        return null;
      case 1:
        if (!form.name.trim()) return "A name is required.";
        if (form.kind === "remote" && !form.upstream_url.trim()) return "The upstream MCP URL is required.";
        if (form.kind === "remote" && form.tool_access === "selected" && selectedTools(form).length === 0) return "Select at least one tool, or allow every tool the server offers.";
        if (form.kind === "rest_to_mcp" && !form.source_api_id) return "Choose the source API.";
        if (form.kind === "rest_to_mcp" && !form.primitives.some((p) => p.selected)) return "Select at least one operation to expose.";
        return null;
      case 2:
        if (form.consumer_auth === "keyless" && !form.confirm_keyless) return "Confirm that the proxy may be keyless.";
        if (form.consumer_auth === "oauth21" && parseList(form.authorization_servers).length === 0) return "Enter at least one authorization server.";
        if (tagOptions.length > 0 && form.gateway_tags.length === 0 && !form.confirm_no_gateway_tags) return "Choose a deployment target or confirm that none is wanted.";
        if (form.publish && form.privacy_score === "") return "Publishing needs a privacy score.";
        if (upstreamIdentityProblem(form, connection)) return upstreamIdentityProblem(form, connection);
        return parseOverrides(form.gateway_overrides).error;
      default:
        return null;
    }
  };

  const next = async () => {
    const problem = validateStep();
    if (problem) {
      setError(problem);
      return;
    }
    setError(null);
    if (step === 2) {
      setBusy(true);
      try {
        const res = await apiClient.post("/mcp-servers/register?dry_run=1", buildPayload(form, discoveredTools, connection));
        setPreview(res.data);
        setAccepted(false);
        setStep(3);
      } catch (err) {
        if (showWorkspaceError(err)) return;
        setError(apiErrorDetail(err, `The ${product} rejected the definition`));
      } finally {
        setBusy(false);
      }
      return;
    }
    setStep(step + 1);
  };

  const create = async () => {
    setBusy(true);
    setError(null);
    try {
      const res = await apiClient.post("/mcp-servers/register", {
        ...buildPayload(form, discoveredTools, connection),
        ...(accepted ? { accepted_upstream_audiences: audiences } : {}),
      });
      navigate(`/admin/mcp-servers/${res.data.server.id}`);
    } catch (err) {
      if (showWorkspaceError(err)) return;
      setError(apiErrorDetail(err, "Registration failed"));
    } finally {
      setBusy(false);
    }
  };

  if (loading) {
    return (
      <Box sx={{ p: 3, display: "flex", justifyContent: "center" }}>
        <CircularProgress />
      </Box>
    );
  }
  if (status && !status.available) return <TykUpsell />;
  if (status && !status.enabled) return <TykDisabledNotice status={status} />;

  const setPrimitive = (i, patch) => setForm((f) => ({ ...f, primitives: f.primitives.map((q, j) => (j === i ? { ...q, ...patch } : q)) }));

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Register MCP server</Typography>
        <SecondaryLinkButton startIcon={<ArrowBackIcon />} onClick={() => navigate("/admin/mcp-servers")} color="inherit">
          Back to MCP servers
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          {connection
            ? `Create an MCP proxy on a connected Tyk ${product} from here.`
            : "Create an MCP proxy on a connected Tyk Dashboard or Tyk Gateway from here."}{" "}
          The Tyk Gateway serves it; AI Studio catalogues it, publishes it to tool catalogs and mints keys for the Apps that use it.
        </Typography>
      </Box>
      <ContentBox sx={{ pt: 0 }}>
        <Stepper activeStep={step} sx={{ mb: 3 }}>
          {STEPS.map((label) => (
            <Step key={label}>
              <StepLabel>{label}</StepLabel>
            </Step>
          ))}
        </Stepper>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)} data-testid="page-error">
            {error}
          </Alert>
        )}

        {step === 0 && (
          <Section title="Connection and kind" description="Where the proxy is created and what it fronts.">
            <Grid container spacing={3}>
              <Grid item xs={12} md={6}>
                <TextField select fullWidth label="Tyk connection" value={form.connection_id} onChange={set("connection_id")} inputProps={{ "data-testid": "connection" }} helperText="Only active connections in full mode can create proxies.">
                  {connections.map((c) => (
                    <MenuItem key={c.id} value={String(c.id)}>
                      {c.name}
                    </MenuItem>
                  ))}
                </TextField>
                {connections.length === 0 && (
                  <Alert severity="info" sx={{ mt: 2 }}>
                    No connection runs in full mode. Registration needs a connection in full mode (on a Tyk Dashboard, a user that may create APIs and policies); set the connection's mode to full under Settings → Tyk Connections.
                  </Alert>
                )}
              </Grid>
              <Grid item xs={12} md={6}>
                <TextField select fullWidth label="Kind" value={form.kind} onChange={set("kind")} inputProps={{ "data-testid": "kind" }}>
                  <MenuItem value="remote">Remote MCP server (proxy an existing MCP endpoint)</MenuItem>
                  <MenuItem value="rest_to_mcp" disabled={!restSupported}>
                    REST API to MCP {restSupported ? "" : "(needs Tyk 5.15+)"}
                  </MenuItem>
                </TextField>
              </Grid>
              {/* Workspace (Enterprise): where the catalogued server lands. */}
              <Grid item xs={12} md={6}>
                <WorkspaceSelect
                  permission={P.MCP_SERVERS_WRITE}
                  value={form.workspace_id}
                  onChange={setWorkspace}
                  error={workspaceError}
                  helperText="The Workspace the server is created in."
                />
              </Grid>
            </Grid>
          </Section>
        )}

        {step === 1 && (
          <Section title="Proxy details" description={form.kind === "remote" ? "The remote MCP endpoint the gateway fronts." : "The Tyk OAS API whose operations become MCP tools."}>
            <Grid container spacing={3}>
              <Grid item xs={12} md={6}>
                <TextField fullWidth label="Name" value={form.name} onChange={(e) => setForm((f) => ({ ...f, name: e.target.value, listen_path: f.listen_path || "" }))} inputProps={{ "data-testid": "name" }} required />
              </Grid>
              <Grid item xs={12} md={6}>
                <TextField fullWidth label="Listen path" value={form.listen_path} onChange={set("listen_path")} placeholder={form.name ? `/${slugify(form.name)}/` : "/my-mcp/"} inputProps={{ "data-testid": "listen-path" }} helperText="Lowercase letters, digits and dashes, wrapped in slashes. Left empty, it is derived from the name." />
              </Grid>
              {form.kind === "remote" ? (
                <>
                  <Grid item xs={12}>
                    <TextField fullWidth label="Upstream MCP URL" value={form.upstream_url} onChange={setUpstream("upstream_url")} inputProps={{ "data-testid": "upstream-url" }} helperText="The remote MCP server's base URL; the gateway appends /mcp itself (a pasted /mcp suffix is removed). The Tyk Gateway calls it; AI Studio calls it only when you discover its tools." required />
                  </Grid>
                  <Grid item xs={12} md={4}>
                    <TextField fullWidth label="Upstream auth header" value={form.upstream_auth_header_name} onChange={setUpstream("upstream_auth_header_name")} inputProps={{ "data-testid": "upstream-header" }} />
                  </Grid>
                  <Grid item xs={12} md={8}>
                    <TextField fullWidth type="password" label="Upstream auth value (optional)" value={form.upstream_auth_token} onChange={setUpstream("upstream_auth_token")} inputProps={{ "data-testid": "upstream-token" }} helperText={connection?.kind === "gateway" ? "Written into the proxy on every gateway node and kept encrypted in AI Studio to keep the nodes in step. Prefer a gateway secret reference such as $secret_env.WEATHER_TOKEN (read from TYK_SECRET_WEATHER_TOKEN on the gateways) so no literal token lands on their disks; tool discovery needs the literal value." : "Used to discover tools and sent to the Dashboard; never stored in AI Studio."} autoComplete="new-password" />
                  </Grid>
                  <Grid item xs={12}>
                    <AllowInternalHostSwitch
                      checked={form.allow_internal_host}
                      onChange={(v) => setForm((f) => ({ ...f, allow_internal_host: v }))}
                      target="AI Studio's tool discovery call to this upstream's host"
                    />
                  </Grid>
                  <Grid item xs={12}>
                    <ToolAccess
                      form={form}
                      discovery={discovery}
                      onDiscover={discoverTools}
                      onAccessChange={setToolAccess}
                      onToggle={toggleTool}
                      onManualChange={set("manual_tools")}
                    />
                    <ToolOverridesFields form={form} setForm={setForm} connection={connection} />
                  </Grid>
                </>
              ) : (
                <>
                  {/* The same Tyk API could also be imported as a tool. */}
                  <Grid item xs={12}>
                    <Alert severity="info" data-testid="rest-to-mcp-or-tool">
                      {TOOL_VS_MCP_SERVER.mcpServer} If chats and agents in AI Studio should use this API, or AI Studio
                      filters should apply to it, import it under Tools instead.
                    </Alert>
                  </Grid>
                  <Grid item xs={12}>
                    <TextField select fullWidth label="Source API (Tyk OAS)" value={form.source_api_id} onChange={(e) => loadOperations(e.target.value)} inputProps={{ "data-testid": "source-api" }}>
                      {sourceAPIs.map((a) => (
                        <MenuItem key={a.api_id} value={a.api_id}>
                          {a.name} ({a.listen_path})
                        </MenuItem>
                      ))}
                    </TextField>
                  </Grid>
                  <Grid item xs={12}>
                    {opsLoading ? (
                      <CircularProgress size={20} />
                    ) : form.primitives.length > 0 ? (
                      <Table size="small" data-testid="operations">
                        <TableHead>
                          <TableRow>
                            <TableCell>Expose</TableCell>
                            <TableCell>Operation</TableCell>
                            <TableCell>MCP tool name</TableCell>
                            <TableCell>Description</TableCell>
                          </TableRow>
                        </TableHead>
                        <TableBody>
                          {form.primitives.map((p, i) => (
                            <TableRow key={`${p.method} ${p.path}`}>
                              <TableCell>
                                <Checkbox checked={p.selected} onChange={(e) => setPrimitive(i, { selected: e.target.checked })} inputProps={{ "data-testid": `op-${i}` }} />
                              </TableCell>
                              <TableCell>
                                <code>
                                  {p.method} {p.path}
                                </code>
                                {p.operation_id && (
                                  <Typography variant="caption" display="block" color="text.secondary">
                                    {p.operation_id}
                                  </Typography>
                                )}
                              </TableCell>
                              <TableCell>
                                <TextField size="small" value={p.name} onChange={(e) => setPrimitive(i, { name: e.target.value })} inputProps={{ "data-testid": `op-name-${i}` }} />
                              </TableCell>
                              <TableCell>
                                <TextField size="small" fullWidth value={p.description} onChange={(e) => setPrimitive(i, { description: e.target.value })} />
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    ) : (
                      form.source_api_id && <Typography variant="body2">This API has no operations.</Typography>
                    )}
                  </Grid>
                </>
              )}
            </Grid>
          </Section>
        )}

        {step === 2 && (
          <>
            <Section title="Consumer authentication" description="How clients authenticate to the gateway. AI Studio mints keys only for API-key proxies.">
              <Grid container spacing={3}>
                <Grid item xs={12} md={4}>
                  <TextField select fullWidth label="Consumer authentication" value={form.consumer_auth} onChange={set("consumer_auth")} inputProps={{ "data-testid": "consumer-auth" }}>
                    <MenuItem value="auth_token">API key (AI Studio can mint keys)</MenuItem>
                    <MenuItem value="oauth21" disabled={connection?.kind === "gateway"}>
                      OAuth 2.1 (clients bring their own token){connection?.kind === "gateway" ? ": needs a Tyk Dashboard connection" : ""}
                    </MenuItem>
                    <MenuItem value="keyless">Keyless (no credential)</MenuItem>
                  </TextField>
                </Grid>
                {form.consumer_auth === "oauth21" && (
                  <>
                    <Grid item xs={12} md={4}>
                      <TextField fullWidth label="Authorization servers (comma separated)" value={form.authorization_servers} onChange={set("authorization_servers")} inputProps={{ "data-testid": "authorization-servers" }} />
                    </Grid>
                    <Grid item xs={12} md={4}>
                      <TextField fullWidth label="Scopes (optional)" value={form.scopes_supported} onChange={set("scopes_supported")} />
                    </Grid>
                    <Grid item xs={12} md={4}>
                      <TextField fullWidth label="Token audience (optional)" value={form.token_audience} onChange={set("token_audience")} inputProps={{ "data-testid": "token-audience" }} helperText="The audience Tyk requires in each token. Defaults to the proxy's endpoint URL. Set it when your identity provider puts another audience in its tokens, such as an application ID." />
                    </Grid>
                    {/* Administrators only: the API answers anyone else 403. */}
                    {isFullAdmin && (
                      <Grid item xs={12} md={4}>
                        <TextField fullWidth label="Access policy ID (optional)" value={form.jwt_policy_id} onChange={set("jwt_policy_id")} inputProps={{ "data-testid": "jwt-policy-id" }} helperText="The Tyk policy validated tokens get. Leave empty and AI Studio creates one that grants only this proxy (and deletes it with the proxy)." />
                      </Grid>
                    )}
                    <Grid item xs={12} md={8}>
                      <Alert severity="info" data-testid="oauth21-validation-note">
                        Tyk validates the tokens as signed JWTs, using each authorization server's published metadata and JWKS. An authorization server that issues opaque tokens is refused.
                      </Alert>
                    </Grid>
                  </>
                )}
                {form.consumer_auth !== "auth_token" && (
                  <Grid item xs={12} md={8}>
                    <Alert severity={form.consumer_auth === "keyless" ? "warning" : "info"}>
                      {form.consumer_auth === "keyless"
                        ? "Anyone who can reach the gateway can call a keyless proxy. "
                        : "Portal users connect with a token from the authorization server; "}
                      AI Studio does not broker access to this server and the portal shows no Build app button for it.
                      {form.consumer_auth === "keyless" && (
                        <FormControlLabel sx={{ ml: 1 }} control={<Checkbox checked={form.confirm_keyless} onChange={set("confirm_keyless")} inputProps={{ "data-testid": "confirm-keyless" }} />} label="I understand" />
                      )}
                    </Alert>
                  </Grid>
                )}
                {tagOptions.length > 0 && (
                  <Grid item xs={12}>
                    <Typography variant="subtitle2" sx={{ mb: 1 }}>
                      Deployment target
                    </Typography>
                    <Autocomplete
                      multiple
                      options={tagOptions.map((o) => o.tag)}
                      value={form.gateway_tags}
                      onChange={(_, v) => setForm((f) => ({ ...f, gateway_tags: v }))}
                      renderOption={(props, tag) => {
                        const o = tagOptions.find((x) => x.tag === tag);
                        return (
                          <li {...props} key={tag}>
                            <Box>
                              <Typography variant="body2">
                                {tag}
                                {o?.label ? ` · ${o.label}` : ""}
                              </Typography>
                              <Typography variant="caption" color="text.secondary">
                                {o?.verified ? `${o.data_planes.length} data plane(s) reported by MDCB` : "not reported by any data plane"}
                                {o?.description ? ` · ${o.description}` : ""}
                              </Typography>
                            </Box>
                          </li>
                        );
                      }}
                      renderTags={(value, getTagProps) => value.map((tag, index) => <Chip {...getTagProps({ index })} key={tag} size="small" label={tag} color={tagOptions.find((x) => x.tag === tag)?.verified ? "primary" : "default"} />)}
                      renderInput={(params) => <TextField {...params} label="Gateway tags" placeholder="Choose the gateways that should load this proxy" inputProps={{ ...params.inputProps, "data-testid": "gateway-tags" }} />}
                    />
                    {form.gateway_tags.length === 0 && (
                      <FormControlLabel
                        control={<Checkbox checked={form.confirm_no_gateway_tags} onChange={set("confirm_no_gateway_tags")} inputProps={{ "data-testid": "confirm-no-tags" }} />}
                        label="No target: only non-segmented gateways should load this proxy"
                      />
                    )}
                  </Grid>
                )}
              </Grid>
            </Section>

            <UpstreamIdentityFields form={form} setForm={setForm} connection={connection} />

            <Section title="Portal presentation" description="What portal users read about this server, and where it shows up.">
              <Grid container spacing={3}>
                <Grid item xs={12} md={8}>
                  <TextField fullWidth label="Description" value={form.description} onChange={set("description")} inputProps={{ "data-testid": "description" }} />
                </Grid>
                <Grid item xs={12} md={4}>
                  <TextField fullWidth label="Tags (comma separated)" value={form.tags} onChange={set("tags")} />
                </Grid>
                <Grid item xs={12}>
                  <TextField fullWidth multiline rows={3} label="Long description" value={form.long_description} onChange={set("long_description")} />
                </Grid>
                <Grid item xs={12}>
                  <RelationshipPicker
                    label="Tool catalogs this server is published in"
                    itemLabel="catalog"
                    value={form.tool_catalogues}
                    onChange={(next) => setForm((f) => ({ ...f, tool_catalogues: next }))}
                    options={catalogues}
                    idField="id"
                    getOptionLabel={(c) => c.name}
                    helperText="Portal users see this server through the teams granted these catalogs."
                  />
                </Grid>
                <Grid item xs={12} md={4}>
                  <TextField fullWidth type="number" label="Privacy score" value={form.privacy_score} onChange={set("privacy_score")} inputProps={{ "data-testid": "privacy-score", min: 0, max: 100 }} helperText="Required before the server can be published." />
                </Grid>
                <Grid item xs={12} md={4}>
                  <Tooltip title={form.privacy_score === "" ? "Set a privacy score first" : ""}>
                    <FormControlLabel control={<Switch checked={form.publish} onChange={set("publish")} inputProps={{ "data-testid": "publish" }} disabled={form.privacy_score === ""} />} label="Publish to the portal right away" />
                  </Tooltip>
                </Grid>
              </Grid>
            </Section>

            <Section
              title="Advanced: x-tyk-api-gateway overrides"
              description="Optional. A JSON merge-patch (RFC 7396) applied to the x-tyk-api-gateway object AI Studio renders, for Tyk settings this wizard does not offer. A null removes a key. It cannot change where requests go (under upstream only the rate limit, TLS and host-header settings may be set), the listen path, any consumer authentication setting, gateway tags or the proxy's identity; use the fields above for those."
            >
              <TextField
                fullWidth
                multiline
                minRows={4}
                label="x-tyk-api-gateway overrides (JSON)"
                value={form.gateway_overrides}
                onChange={set("gateway_overrides")}
                placeholder={'{"middleware": {"global": {"contextVariables": {"enabled": true}}}}'}
                inputProps={{ "data-testid": "gateway-overrides", spellCheck: false, style: { fontFamily: "monospace" } }}
                error={Boolean(parseOverrides(form.gateway_overrides).error)}
                helperText={
                  parseOverrides(form.gateway_overrides).error ||
                  (connection?.kind === "gateway"
                    ? "Validate and review sends the definition with these overrides to a Tyk Gateway node as a dry run and shows any error it reports."
                    : `AI Studio checks the overrides locally. The ${product} validates them when the proxy is saved, and nothing is saved in AI Studio if it rejects them.`)
                }
              />
            </Section>
          </>
        )}

        {step === 3 && preview && (
          <Section title="Review" description={`The definition AI Studio sends to the ${product}, upstream credentials masked.`}>
            <Box data-testid="preview">
              <Typography variant="body2" sx={{ mb: 1 }}>
                {preview.dashboard_validated
                  ? `The Tyk ${product} validated this definition.`
                  : `AI Studio validated this definition; the ${product} validates it when the proxy is created.`}{" "}
                Clients will reach the server at <code>{preview.endpoint_url || "(set a gateway base URL on the connection)"}</code>.
              </Typography>
              {(preview.warnings || []).map((wng) => (
                <Alert key={wng} severity="warning" sx={{ mb: 1 }}>
                  {wng}
                </Alert>
              ))}
              {audiences.length > 0 && <AcceptUpstreamAudiences audiences={audiences} checked={accepted} onChange={setAccepted} />}
              <Box component="pre" sx={{ ...preStyle, maxHeight: 400 }} data-testid="preview-definition">
                {JSON.stringify(preview.definition, null, 2)}
              </Box>
            </Box>
          </Section>
        )}

        <Box sx={{ display: "flex", justifyContent: "space-between", mb: 3 }}>
          <SecondaryOutlineButton disabled={step === 0 || busy} onClick={() => setStep(step - 1)} data-testid="back">
            Back
          </SecondaryOutlineButton>
          {step < 3 ? (
            <PrimaryButton variant="contained" onClick={next} disabled={busy} data-testid="next">
              {step === 2 ? "Validate and review" : "Next"}
            </PrimaryButton>
          ) : (
            <PrimaryButton variant="contained" onClick={create} disabled={busy || (audiences.length > 0 && !accepted)} data-testid="create">
              {`Create on the ${product}`}
            </PrimaryButton>
          )}
        </Box>
      </ContentBox>
    </>
  );
};

export default MCPServerRegister;
