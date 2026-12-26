import React from "react";
import { Alert, Box, Checkbox, FormControlLabel, Grid, IconButton, MenuItem, Switch, TextField, Typography } from "@mui/material";
import DeleteOutlineIcon from "@mui/icons-material/DeleteOutline";
import Section from "../components/common/Section";
import { SecondaryOutlineButton } from "../styles/sharedStyles";
import { tykSupports } from "./tykShared";

// Upstream identity for a Tyk MCP proxy (Tyk 5.17): how the gateway
// authenticates to the MCP server behind it. A static header is set with
// the upstream auth fields; a token exchange swaps the caller's OAuth token
// at an identity provider. Secrets are write-only: sent to Tyk, never shown.

const TOKEN_TYPE_ACCESS = "urn:ietf:params:oauth:token-type:access_token";
const TOKEN_TYPE_JWT = "urn:ietf:params:oauth:token-type:jwt";

export const initialUpstream = {
  token_exchange: false,
  provider_name: "",
  token_endpoint: "",
  issuers: "",
  grant_type: "token-exchange",
  client_auth_method: "client_secret_basic",
  client_id: "",
  client_secret: "",
  cert_id: "",
  audience: "",
  accept_upstream_audience: false,
  scopes: "",
  timeout: "",
  delegation: false,
  actor_source: "client_credentials",
  actor_token_type: TOKEN_TYPE_ACCESS,
  require_may_act: false,
  actor_token_endpoint: "",
  actor_client_id: "",
  actor_client_secret: "",
  actor_scopes: "",
  actor_header_name: "X-Actor-Token",
  actor_strip: true,
  actor_required: true,
  actor_static_token: "",
};

// UpstreamAudienceLimits says what comes with accepting the upstream's
// audience, which token exchange needs: Tyk checks the exchanged token too.
const UpstreamAudienceLimits = ({ audience }) => (
  <>
    This server also accepts tokens issued for {audience ? <code>{audience}</code> : "the upstream's audience"}. A client that has one can call it without a token made for this server. Analytics do not name the calling agent, and its calls are not booked to an App.
  </>
);

/**
 * exchangeAudiences lists the audiences that the token exchange of a Tyk
 * definition asks for, or is null without token exchange.
 */
export const exchangeAudiences = (text) => {
  let tyk;
  try {
    tyk = JSON.parse(text)?.["x-tyk-api-gateway"];
  } catch {
    return null;
  }
  const values = (o) => Object.values(o || {});
  const on = values(tyk?.server?.authentication?.securitySchemes)
    .map((s) => s?.tokenExchange)
    .filter((t) => t?.enabled);
  if (!on.length) return null;
  const own = on.flatMap((t) => (Array.isArray(t.providers) ? t.providers : []).map((p) => p?.defaultTarget?.audience));
  const parts = ["operations", "mcpTools", "mcpResources", "mcpPrompts"].flatMap((k) => values(tyk.middleware?.[k])).map((v) => v?.exchange);
  return [...new Set([...own, ...parts.filter((e) => e?.enabled).map((e) => e.audience)].filter((a) => typeof a === "string" && a))].sort();
};

/** AcceptUpstreamAudience is the administrator's choice, off by default. */
export const AcceptUpstreamAudience = ({ audience, checked, onChange }) => (
  <Box data-testid="accept-audience-box">
    <FormControlLabel
      control={<Checkbox checked={checked} onChange={(e) => onChange(e.target.checked)} inputProps={{ "data-testid": "accept-upstream-audience" }} />}
      label="Accept tokens for the upstream's audience"
    />
    <Alert severity="warning">
      Token exchange needs this, because Tyk checks the exchanged token once more. <UpstreamAudienceLimits audience={audience} /> The audience must not be used by another MCP server.
    </Alert>
  </Box>
);

const list = (s) =>
  (s || "")
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);

// tokenExchangeOffered: a token exchange needs OAuth 2.1 consumer
// authentication (the caller's token is the subject token) on a remote proxy.
export const tokenExchangeOffered = (f) => f.kind === "remote" && f.consumer_auth === "oauth21";

// delegationOffered: an actor token needs Tyk 5.17 and the token exchange
// grant; Tyk supports none with jwt-bearer.
const delegationOffered = (u, connection) => u.grant_type !== "jwt-bearer" && tykSupports(connection, "token_exchange_actor");

/**
 * buildUpstreamIdentity returns the register request's upstream_identity and
 * tool_overrides for the wizard state, or {} when neither is set.
 */
export const buildUpstreamIdentity = (f, connection) => {
  const out = {};
  const u = f.upstream || initialUpstream;
  if (tokenExchangeOffered(f) && u.token_exchange) {
    const te = {
      provider_name: u.provider_name.trim(),
      token_endpoint: u.token_endpoint.trim(),
      issuers: list(u.issuers),
      grant_type: u.grant_type,
      client_auth_method: u.client_auth_method,
      client_id: u.client_id.trim(),
      audience: u.audience.trim(),
      accept_upstream_audience: u.accept_upstream_audience,
      scopes: list(u.scopes),
      timeout: u.timeout.trim(),
    };
    if (u.client_auth_method === "private_key_jwt") te.cert_id = u.cert_id.trim();
    else te.client_secret = u.client_secret;
    if (u.delegation && delegationOffered(u, connection)) {
      const a = { source: u.actor_source, actor_token_type: u.actor_token_type, require_may_act: u.require_may_act };
      if (u.actor_source === "client_credentials") {
        Object.assign(a, { token_endpoint: u.actor_token_endpoint.trim(), client_id: u.actor_client_id.trim(), client_secret: u.actor_client_secret, scopes: list(u.actor_scopes) });
      } else if (u.actor_source === "header") {
        Object.assign(a, { header_name: u.actor_header_name.trim(), strip: u.actor_strip, required: u.actor_required });
      } else {
        a.static_token = u.actor_static_token;
      }
      te.actor = a;
    }
    out.upstream_identity = { mode: "token_exchange", token_exchange: te };
  }
  const overrides = (f.tool_overrides || []).filter((o) => o.tool_name.trim());
  if (f.kind === "remote" && overrides.length > 0 && tykSupports(connection, "remote_tool_overrides")) {
    out.tool_overrides = overrides.map((o) => ({ tool_name: o.tool_name.trim(), name: o.name.trim(), description: o.description.trim() }));
  }
  return out;
};

// upstreamIdentityProblem returns the first thing the wizard must fix. What
// the connection cannot take (delegation, tool overrides) is not sent
// (buildUpstreamIdentity), so it is not checked either.
export const upstreamIdentityProblem = (f, connection) => {
  const overrides = (f.tool_overrides || []).filter((o) => o.tool_name.trim());
  if (f.kind === "remote" && tykSupports(connection, "remote_tool_overrides")) {
    const seen = new Set();
    for (const o of overrides) {
      const name = o.tool_name.trim();
      if (seen.has(name)) return `The tool ${name} has more than one override.`;
      seen.add(name);
    }
  }
  const exchange = tokenExchangeOffered(f) && f.upstream?.token_exchange;
  if (tokenExchangeOffered(f) && !exchange && f.upstream_auth_token && ["", "authorization"].includes((f.upstream_auth_header_name || "").trim().toLowerCase()))
    return "With OAuth 2.1 the Authorization header holds the client's token: on the previous step, choose another header for the upstream auth value, such as X-API-Key.";
  const u = f.upstream || initialUpstream;
  if (!exchange) return null;
  if (f.upstream_auth_token) return "Token exchange replaces the static upstream auth value: clear it on the previous step.";
  if (!u.token_endpoint.trim()) return "Enter the identity provider's token endpoint for the token exchange.";
  if (!u.audience.trim()) return "Enter the audience that the exchanged token carries.";
  if (!u.accept_upstream_audience) return "Token exchange needs this server to accept tokens for the upstream's audience: confirm it, or turn token exchange off.";
  if (!u.client_id.trim()) return "Enter the client id the gateway uses at the identity provider.";
  if (u.client_auth_method === "private_key_jwt") {
    if (!u.cert_id.trim()) return "Enter the id of the certificate in Tyk that signs the client assertion.";
  } else if (!u.client_secret) return "Enter the client secret (or a reference such as vault://path) for the token exchange.";
  if (u.delegation && delegationOffered(u, connection)) {
    if (u.actor_source === "client_credentials" && (!u.actor_token_endpoint.trim() || !u.actor_client_id.trim() || !u.actor_client_secret)) return "Enter the actor token endpoint, client id and client secret.";
    if (u.actor_source === "header" && !u.actor_header_name.trim()) return "Enter the header the caller sends the actor token in.";
    if (u.actor_source === "static" && !u.actor_static_token) return "Enter the static actor token.";
  }
  return null;
};

const secretHelp = "Write-only: sent to Tyk, never shown or stored in AI Studio. A reference such as env://NAME, secrets://name or vault://path is passed to Tyk to resolve.";

/** UpstreamIdentityFields is the wizard's token exchange section (step 2). */
export const UpstreamIdentityFields = ({ form, setForm, connection }) => {
  if (!tokenExchangeOffered(form)) return null;
  const u = form.upstream || initialUpstream;
  const setU = (k) => (e) => {
    const v = e?.target?.type === "checkbox" ? e.target.checked : e.target.value;
    setForm((f) => ({ ...f, upstream: { ...(f.upstream || initialUpstream), [k]: v } }));
  };
  const actorOffered = delegationOffered(u, connection);
  return (
    <Section
      title="Upstream identity: token exchange"
      description="The gateway exchanges the caller's OAuth token at your identity provider and sends the result to the MCP server, so the server sees who is calling rather than a shared credential."
    >
      <FormControlLabel
        control={<Switch checked={u.token_exchange} onChange={setU("token_exchange")} inputProps={{ "data-testid": "token-exchange" }} />}
        label="Exchange the caller's token for the upstream"
      />
      {u.token_exchange && (
        <Grid container spacing={3} sx={{ mt: 0 }}>
          <Grid item xs={12} md={6}>
            <TextField
              select
              fullWidth
              label="Grant"
              value={u.grant_type}
              onChange={setU("grant_type")}
              inputProps={{ "data-testid": "grant-type" }}
              helperText="JWT bearer here is delegation at your identity provider (RFC 7523): the caller's token is sent as the assertion. It is not Tyk's upstream JWT bearer, where the gateway signs its own assertion and no user is involved."
            >
              <MenuItem value="token-exchange">Token exchange (RFC 8693)</MenuItem>
              <MenuItem value="jwt-bearer">JWT bearer delegation at the identity provider (RFC 7523)</MenuItem>
            </TextField>
          </Grid>
          <Grid item xs={12} md={6}>
            <TextField fullWidth label="Token endpoint" value={u.token_endpoint} onChange={setU("token_endpoint")} inputProps={{ "data-testid": "te-token-endpoint" }} required />
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField fullWidth label="Provider name" value={u.provider_name} onChange={setU("provider_name")} placeholder="idp" />
          </Grid>
          <Grid item xs={12} md={8}>
            <TextField fullWidth label="Token issuers this provider exchanges (comma separated, optional)" value={u.issuers} onChange={setU("issuers")} />
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField select fullWidth label="Client authentication" value={u.client_auth_method} onChange={setU("client_auth_method")}>
              <MenuItem value="client_secret_basic">Client secret (basic)</MenuItem>
              <MenuItem value="client_secret_post">Client secret (post)</MenuItem>
              <MenuItem value="private_key_jwt">Private key JWT (certificate in Tyk)</MenuItem>
            </TextField>
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField fullWidth label="Client id" value={u.client_id} onChange={setU("client_id")} inputProps={{ "data-testid": "te-client-id" }} required />
          </Grid>
          <Grid item xs={12} md={4}>
            {u.client_auth_method === "private_key_jwt" ? (
              <TextField fullWidth label="Certificate id in Tyk" value={u.cert_id} onChange={setU("cert_id")} required />
            ) : (
              <TextField fullWidth type="password" label="Client secret" value={u.client_secret} onChange={setU("client_secret")} inputProps={{ "data-testid": "te-client-secret" }} helperText={secretHelp} autoComplete="new-password" required />
            )}
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField fullWidth label="Audience" value={u.audience} onChange={setU("audience")} inputProps={{ "data-testid": "te-audience" }} helperText="The audience that the exchanged token carries." required />
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField fullWidth label="Scopes (comma separated, optional)" value={u.scopes} onChange={setU("scopes")} />
          </Grid>
          <Grid item xs={12} md={4}>
            <TextField fullWidth label="Timeout (optional)" value={u.timeout} onChange={setU("timeout")} placeholder="15s" />
          </Grid>
          <Grid item xs={12}>
            <AcceptUpstreamAudience audience={u.audience.trim()} checked={u.accept_upstream_audience} onChange={(v) => setForm((f) => ({ ...f, upstream: { ...(f.upstream || initialUpstream), accept_upstream_audience: v } }))} />
          </Grid>
          <Grid item xs={12}>
            {actorOffered ? (
              <FormControlLabel
                control={<Switch checked={u.delegation} onChange={setU("delegation")} inputProps={{ "data-testid": "delegation" }} />}
                label="Delegation: also send an actor token, so the upstream sees the user and the agent"
              />
            ) : (
              <Typography variant="body2" color="text.secondary" data-testid="impersonation-only">
                The upstream receives a token for the user (impersonation).{" "}
                {u.grant_type === "jwt-bearer" ? "An actor token for the agent needs the token exchange grant (RFC 8693)." : "Delegation with an actor token needs Tyk 5.17."}
              </Typography>
            )}
          </Grid>
          {actorOffered && u.delegation && (
            <>
              <Grid item xs={12} md={4}>
                <TextField select fullWidth label="Actor token source" value={u.actor_source} onChange={setU("actor_source")} inputProps={{ "data-testid": "actor-source" }}>
                  <MenuItem value="client_credentials">The gateway fetches it (client credentials)</MenuItem>
                  <MenuItem value="header">The caller sends it in a header</MenuItem>
                  <MenuItem value="static">A fixed token (testing only)</MenuItem>
                </TextField>
              </Grid>
              <Grid item xs={12} md={4}>
                <TextField select fullWidth label="Actor token type" value={u.actor_token_type} onChange={setU("actor_token_type")}>
                  <MenuItem value={TOKEN_TYPE_ACCESS}>Access token</MenuItem>
                  <MenuItem value={TOKEN_TYPE_JWT}>JWT (RFC-strict identity providers)</MenuItem>
                </TextField>
              </Grid>
              <Grid item xs={12} md={4}>
                <FormControlLabel control={<Checkbox checked={u.require_may_act} onChange={setU("require_may_act")} />} label="Require the user's token to allow this actor (may_act)" />
              </Grid>
              {u.actor_source === "client_credentials" && (
                <>
                  <Grid item xs={12} md={6}>
                    <TextField fullWidth label="Actor token endpoint" value={u.actor_token_endpoint} onChange={setU("actor_token_endpoint")} inputProps={{ "data-testid": "actor-token-endpoint" }} required />
                  </Grid>
                  <Grid item xs={12} md={6}>
                    <TextField fullWidth label="Actor scopes (comma separated, optional)" value={u.actor_scopes} onChange={setU("actor_scopes")} />
                  </Grid>
                  <Grid item xs={12} md={6}>
                    <TextField fullWidth label="Actor client id" value={u.actor_client_id} onChange={setU("actor_client_id")} inputProps={{ "data-testid": "actor-client-id" }} required />
                  </Grid>
                  <Grid item xs={12} md={6}>
                    <TextField fullWidth type="password" label="Actor client secret" value={u.actor_client_secret} onChange={setU("actor_client_secret")} inputProps={{ "data-testid": "actor-client-secret" }} helperText={secretHelp} autoComplete="new-password" required />
                  </Grid>
                </>
              )}
              {u.actor_source === "header" && (
                <>
                  <Grid item xs={12} md={4}>
                    <TextField fullWidth label="Actor token header" value={u.actor_header_name} onChange={setU("actor_header_name")} inputProps={{ "data-testid": "actor-header-name" }} />
                  </Grid>
                  <Grid item xs={12} md={4}>
                    <FormControlLabel control={<Checkbox checked={u.actor_strip} onChange={setU("actor_strip")} />} label="Remove it before the upstream" />
                  </Grid>
                  <Grid item xs={12} md={4}>
                    <FormControlLabel control={<Checkbox checked={u.actor_required} onChange={setU("actor_required")} />} label="Reject calls without it" />
                  </Grid>
                </>
              )}
              {u.actor_source === "static" && (
                <Grid item xs={12} md={6}>
                  <TextField fullWidth type="password" label="Static actor token" value={u.actor_static_token} onChange={setU("actor_static_token")} inputProps={{ "data-testid": "actor-static-token" }} helperText={secretHelp} autoComplete="new-password" required />
                </Grid>
              )}
            </>
          )}
        </Grid>
      )}
    </Section>
  );
};

/** ToolOverridesFields renames or describes remote tools (Tyk 5.17). */
export const ToolOverridesFields = ({ form, setForm, connection }) => {
  if (form.kind !== "remote" || !tykSupports(connection, "remote_tool_overrides")) return null;
  const rows = form.tool_overrides || [];
  const setRow = (i, patch) => setForm((f) => ({ ...f, tool_overrides: (f.tool_overrides || []).map((r, j) => (j === i ? { ...r, ...patch } : r)) }));
  return (
    <Box data-testid="tool-overrides" sx={{ mt: 2 }}>
      <Typography variant="subtitle2">Tool names and descriptions (optional)</Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Expose an upstream tool under another name or description.
      </Typography>
      {rows.map((r, i) => (
        <Grid container spacing={2} key={i} sx={{ mb: 1 }} alignItems="center">
          <Grid item xs={12} md={3}>
            <TextField size="small" fullWidth label="Upstream tool" value={r.tool_name} onChange={(e) => setRow(i, { tool_name: e.target.value })} inputProps={{ "data-testid": `override-tool-${i}` }} />
          </Grid>
          <Grid item xs={12} md={3}>
            <TextField size="small" fullWidth label="Exposed name" value={r.name} onChange={(e) => setRow(i, { name: e.target.value })} inputProps={{ "data-testid": `override-name-${i}` }} />
          </Grid>
          <Grid item xs={12} md={5}>
            <TextField size="small" fullWidth label="Description" value={r.description} onChange={(e) => setRow(i, { description: e.target.value })} />
          </Grid>
          <Grid item xs={12} md={1}>
            <IconButton aria-label={`Remove override ${i + 1}`} onClick={() => setForm((f) => ({ ...f, tool_overrides: (f.tool_overrides || []).filter((_, j) => j !== i) }))}>
              <DeleteOutlineIcon />
            </IconButton>
          </Grid>
        </Grid>
      ))}
      <SecondaryOutlineButton data-testid="add-tool-override" onClick={() => setForm((f) => ({ ...f, tool_overrides: [...(f.tool_overrides || []), { tool_name: "", name: "", description: "" }] }))}>
        Add a tool override
      </SecondaryOutlineButton>
    </Box>
  );
};

const GRANT_LABELS = { "token-exchange": "token exchange (RFC 8693)", "jwt-bearer": "JWT bearer delegation (RFC 7523)" };
const ACTOR_LABELS = { client_credentials: "fetched by the gateway (client credentials)", header: "sent by the caller", static: "a fixed token (testing only)" };

/**
 * UpstreamIdentitySummary describes a server's upstream identity (detail
 * page). audiences are those the server accepts in tokens; ownValidation says
 * that a push from this page can accept another one.
 */
export const UpstreamIdentitySummary = ({ identity, audiences = [], ownValidation = false }) => {
  if (!identity || !["none", "static_header", "token_exchange"].includes(identity.mode)) return null;
  if (identity.mode === "none") return <Typography variant="body2" data-testid="upstream-identity">No fixed header or token exchange is set for the upstream MCP server.</Typography>;
  if (identity.mode === "static_header")
    return (
      <Typography variant="body2" data-testid="upstream-identity">
        The gateway sends a fixed credential in the <code>{identity.header_name}</code> header: the upstream sees the proxy, not the caller.
      </Typography>
    );
  return (
    <Box data-testid="upstream-identity">
      {(identity.providers || []).map((p, i) => (
        <Alert key={i} severity="info" sx={{ mb: 1 }}>
          {p.delegation ? "This server receives a delegated user + agent token" : "This server receives a token for the user (impersonation)"}, exchanged at <code>{p.token_endpoint}</code> by {GRANT_LABELS[p.grant_type] || p.grant_type}
          {p.audience ? (
            <>
              {" "}
              for <code>{p.audience}</code>
            </>
          ) : null}
          .
          {p.actor && (
            <>
              {" "}
              The actor token is {ACTOR_LABELS[p.actor.source] || p.actor.source}
              {p.actor.require_may_act ? "; the user's token must allow the actor (may_act)" : ""}.
            </>
          )}
        </Alert>
      ))}
      {(identity.providers || [])
        // Without audiences the server checks none, so only a missing target matters.
        .filter((p) => audiences.length > 0 || (!p.audience && p.grant_type !== "jwt-bearer"))
        .map((p, i) =>
          !p.audience && p.grant_type === "jwt-bearer" ? (
            <Alert key={`audience-${i}`} severity="warning" sx={{ mb: 1 }} data-testid="audience-unknown">
              This provider names no audience, so AI Studio cannot tell whether this server accepts the exchanged token. Set the provider&apos;s default audience to the one your identity provider issues.
            </Alert>
          ) : !p.audience ? (
            <Alert key={`audience-${i}`} severity="warning" sx={{ mb: 1 }} data-testid="audience-missing">
              This provider names no audience. Tyk does not exchange the caller&apos;s token, except for a tool or path that names one. Set the provider&apos;s default audience or turn token exchange off.
            </Alert>
          ) : audiences.includes(p.audience) ? (
            <Alert key={`audience-${i}`} severity="warning" sx={{ mb: 1 }} data-testid="audience-accepted">
              <UpstreamAudienceLimits audience={p.audience} />
            </Alert>
          ) : (
            <Alert key={`audience-${i}`} severity="error" sx={{ mb: 1 }} data-testid="audience-not-accepted">
              Tyk refuses the calls of this server: it does not accept tokens for the upstream&apos;s audience.{" "}
              {ownValidation ? "Accept it when you push the definition." : "Add it to the allowed audiences of the server's JWT scheme at Tyk."}
            </Alert>
          ),
        )}
    </Box>
  );
};
