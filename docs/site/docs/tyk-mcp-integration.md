# Tyk Dashboard MCP Integration

:::note Enterprise Edition
The Tyk Dashboard MCP integration is an Enterprise Edition feature. In
Community Edition the Settings → Tyk Connections page shows what the feature
offers and every integration route answers `403`.
:::

:::tip No Dashboard?
The same features work against open-source Tyk Gateways directly, for MCP
proxies and keys only: see
[Tyk Gateway (open source) MCP Connections](./tyk-oss-gateway-mcp.md).
:::

Tyk Gateway terminates the Model Context Protocol natively: an **MCP proxy**
is a Tyk OAS API definition with MCP middleware, per-primitive policies,
OAuth 2.1 protected-resource metadata and MCP analytics. This integration
makes those proxies part of AI Studio without moving a single MCP request
through AI Studio:

- **Discovery.** MCP proxies on a Tyk Dashboard are imported, reviewed,
  scored for privacy and published to the AI Portal as an asset class, next
  to LLMs, tools and data sources.
- **Access.** Portal users bind MCP servers to their Apps. For servers that
  authenticate with an API key, AI Studio mints a Tyk key for the App from
  policies an administrator pinned, shows it once, and keeps the key in step
  with those policies afterwards. For OAuth, mTLS and keyless servers it
  records who has access and tells the user how to connect.
- **Registration.** An administrator creates a new MCP proxy on the
  Dashboard from AI Studio, or a portal user asks for one through the
  submission queue.
- **Audit.** Every key, grant, push and download is in the ledger and the
  [audit trail](audit-trail.md), and the access report answers "who reaches
  what".

The Tyk Gateway stays the only data plane. Clients call the proxy's listen
path on the gateway with the key (or token) they hold; AI Studio is never on
that path.

An MCP server is not the same thing as a [Tool](./tools.md) that has MCP
switched on as an access method. A tool's MCP endpoint is served by AI Studio
itself, runs the tool's filters and takes the App's own credential. See
[Tools and MCP servers](./tools.md#tools-and-mcp-servers) for when to use
which. In the portal both are labelled with who serves them, and an App page
gives one MCP client configuration that covers the App's tools and its MCP
servers.

## Connections and trust modes

A **connection** is one Tyk Dashboard URL and one Dashboard user access
key. Several connections are supported; every imported server, cached policy
and minted key belongs to exactly one. Connections live under Settings →
Tyk Connections.

The Dashboard user's permissions are the trust boundary. The connection's
**mode** can only narrow what AI Studio does with them:

| Mode | AI Studio may | Dashboard user needs | Typical organisation |
|---|---|---|---|
| `catalogue` | import MCP proxies and policies; read back keys it minted earlier | APIs read, policies read | The platform team owns APIM; the AI team discovers and publishes. Registrations become handoff packages. |
| `broker` | catalogue, plus mint, update and revoke keys against pinned policies | plus keys write | The AI team runs the portal on top of platform-managed proxies. |
| `full` | broker, plus create and edit MCP proxies and create policies | plus APIs write, policies write | One team owns both, or high trust. |

On activation, and on every sync, AI Studio **probes** the Dashboard with
side-effect-free calls and records what it can prove. The Dashboard offers
no permission introspection for API keys, so write capabilities stay
`unverified` until the first real write succeeds, and the first `401`/`403`
marks the connection **degraded** with the failing capability named. The
effective mode is the lower of the declared mode and what the probe found.

Activating a connection is an `execute` action on the `tyk-connections`
resource. The administrator who created the connection cannot activate it:
another administrator must. On an installation with a single administrator,
set `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR=false` to allow it (before 2.4 this
was the default).

When AI Studio runs inside the Tyk Dashboard, the Dashboard provides one
connection itself. It is marked **Managed by host**: AI Studio activates it
on its own, the Dashboard URL, organisation, trust mode, gateway URL and
access key are set by the Dashboard and read-only here, and it cannot be
deleted. Its name, sync interval and governance settings are yours to edit,
and you can disable it.

Connections serve more than MCP: the Tools list's **Import OpenAPI** wizard
imports a Tyk OAS API as a tool through the same connection (see
[Tools](./tools.md#importing-from-a-tyk-dashboard-enterprise)), and can add a
connection inline. That import needs only `tools:write` plus a connection
whose Dashboard user may read APIs; a pending connection is enough, so a
tool author with `tyk-connections:write` can connect a Dashboard without an
activator.

### Dashboard user recipes

Create a dedicated Dashboard user per connection and give it a user group
with exactly these permissions:

- **catalogue**: `apis: read`, `policy: read`, `mcps: read` (Dashboard 5.13
  and later expose MCP proxies under their own permission).
- **broker**: the above plus `keys: write`. The Dashboard must also let
  AI Studio [change keys by their hash](#dashboard-settings-for-keys).
- **full**: the above plus `apis: write`, `policy: write`, `mcps: write`.

The admin secret is never accepted. The organisation id is entered on the
connection (pre-filled from a key preview when the Dashboard returns it) and
every imported object is checked against it.

### Dashboard settings for keys

A Dashboard that hashes its keys refuses to change or delete them by hash
unless you allow it. For connections in broker or full mode, set these in the
Dashboard's `tyk_analytics.conf` and restart the Dashboard. Both are off by
default.

| Setting | | Without it |
|---|---|---|
| `enable_update_key_by_hash: true` | Required | AI Studio cannot pause, resume or narrow a key, and a connection with active keys cannot be disabled. If deleting is not allowed either, a key cannot be stopped at all: AI Studio shows an error, and the key keeps working. |
| `enable_delete_key_by_hash: true` | Recommended | A revoked key stays at Tyk, switched off. |

Both settings apply to the whole Dashboard, not only to AI Studio's keys: they
allow keys to be changed or deleted by their hash. Check who has permission to
manage keys there.

Tyk Gateway connections, and Dashboards without key hashing, need neither.

### API template

A connection can name a Dashboard **API template** (Assets → API templates;
the template's custom id or database id). Its defaults are merged into every
MCP proxy AI Studio creates on that connection, whether an administrator
registers it or a community submission is approved, and again on every push
from AI Studio, so an edit never strips them. This is how a platform team
says "publish MCP proxies as you like, but every one of them carries our
traffic logging, caching, middleware and tags". The merge follows the
Dashboard's own rule for `POST /api/apis/oas?templateID=`: the template is
the base, the registration's own values win on conflicts, arrays are
replaced rather than combined, and the template's identity fields are
dropped. A Dashboard 5.14 ignores `templateID` on the MCP endpoint, which is
why AI Studio fetches the asset (`GET /api/assets/{id}`) and merges it
itself. The probe records `template_read`; a template that cannot be fetched
fails registration closed rather than creating an ungoverned proxy.

### Segmented gateways and MDCB

Where gateways are segmented, a proxy is only loaded by gateways whose tags
match its `gatewayTags`. A connection can learn the tags in two ways:

- **MDCB.** Set the MDCB URL and access token and AI Studio calls
  `/dataplanes` on every probe and sync, keeping the group id, tags, node
  count, versions and health of each data plane. The raw response, which
  carries each node's own API key, is never stored or logged.
- **Known tags.** Maintain a list of tags with labels for stacks without
  MDCB.

The **deployment target** control (registration wizard, submission form,
reviewer page) only renders when a connection knows at least one tag, and
warns when none is chosen. A per-tag public gateway URL on the connection
lets the portal show the right endpoint for each target.

### Endpoint URLs in the portal

AI Studio does not proxy MCP traffic, so the URL portal users see is where
the **Tyk Gateway** serves the proxy. It is not `PROXY_URL`, which is the
URL of AI Studio's own gateway for LLMs and AI Studio tools.

AI Studio builds the URL, in this order:

1. **The proxy's custom domain.** A proxy with `server.customDomain` enabled
   gets `scheme://<custom domain><listen path><transport path>`.
   - The scheme is that of the connection's public gateway base URL, or
     https when none is set.
   - Tyk serves such a proxy on that host only (with `enable_custom_domains`
     on the gateways).
   - Domain patterns such as `{tenant:[a-z]+}.example.com` name no single URL
     and are ignored.
2. **The per-tag public URL** of each gateway tag the proxy is deployed to
   (segmented gateways). Portal users see one URL per target.
3. **The connection's public gateway base URL**, typically the load
   balancer in front of the gateways, plus the listen path and transport
   path, for example `https://gateway.example.com/weather/mcp`.

With none of them set, the portal says the URL is not configured. Changing
the base URLs on a connection runs a sync at the next poll, and every
server's URL follows, whether or not its definition changed. The Gateway's
own `servers` entries in the definition are ignored: they name the gateway's
listen address, not what clients can reach.

## Discovery and publishing

Each active connection is synced on its interval (`sync_interval_seconds`,
never below `TYK_MCP_SYNC_MIN_INTERVAL`) by whichever AI Studio node claims
it; "Sync now" on the connection or the servers page runs it at once. A sync
lists every MCP proxy, derives the catalogue fields (listen path, transport
path, kind, consumer authentication, primitives, gateway tags), stores the
definition with upstream credentials masked, refreshes the policy cache and
reconciles minted keys.

Imported servers appear under Context management → MCP servers,
unpublished. Before publishing, an administrator:

1. sets a **privacy score** (there is no platform default; an imported server
   has none until someone decides),
2. adds it to the **tool catalogs** whose teams may see it in the portal
   (Catalogs → Teams, exactly as for tools),
3. optionally pins a **policy bundle** so keys can be minted for it.

A server can only be published while its proxy is active on the Dashboard. A
proxy that disappears from the Dashboard is marked missing, unpublished, and
its keys are suspended; if the same proxy id comes back, the server resumes
and the keys are restored.

Presentation (name override, descriptions, logo, tags), privacy score,
catalogs and bundle are AI Studio's and survive every sync; everything derived from
the definition follows the Dashboard.

## Policy bundles and keys

Tyk policies are templates: a key carries policy ids, and Tyk applies the
policies' access rights and limits at request time. AI Studio never creates
a policy per App. Instead an administrator pins a **bundle** on each MCP
server, in the spirit of the Tyk Developer Portal's products and plans:

- exactly one **access policy** whose access rights name the proxy
  (unpartitioned, or carrying the `acl` partition), and
- any number of **consumption policies** carrying the `rate_limit` and/or
  `quota` partitions.

A key minted for an App carries the union of the bundles of every MCP
server the App uses on that connection. Editing a pinned policy on the
Dashboard changes every key at once, with no AI Studio involvement. A policy
with the `per_api` partition cannot be pinned next to anything else, which
is Tyk's own rule.

On a full-mode connection the **Create policy** button on the server page
writes a partitioned access or consumption policy to the Dashboard, tagged
`studio-managed`, and pins it in the same call. Those policies can be edited
from AI Studio; policies created elsewhere are linked to the Dashboard.

### Minting

Once an App that uses an MCP server is approved, its owner sees **Get access
key** on the App page, one per connection. Minting:

1. inserts the ledger row first, so a second mint for the same App and
   connection fails before any Dashboard call,
2. creates the key on the Dashboard with the desired policy ids, an alias,
   metadata (`studio_app_id`, `studio_app_name`, `studio_user_id` of the
   App's owner, `studio_connection_id`, `studio_credential_id`,
   `studio_version`; no e-mail address), the `ai-studio` tag and the expiry
   from the connection's key defaults,
3. returns the key **once**, with the endpoint of every server it reaches
   and an `mcp-remote` snippet, in a response sent with
   `Cache-Control: no-store`.

The plaintext is never stored. AI Studio keeps the key hash (and, on a
Dashboard that runs unhashed keys, the plaintext id encrypted at rest,
because that is the only way to update or delete such a key). Administrators
can mint on a user's behalf, rotate, suspend, resume and revoke from AI
Portal → MCP credentials; every one of those is an `execute` action on the
`mcp-credentials` resource.

Only an **active** key can be rotated. Rotating a suspended key would mint an
active one and lift the suspension, so AI Studio refuses it with "resume it
first". If minting the new key fails, the old key keeps its status. If the new
key is minted but the old one can't be revoked on the Dashboard:
- The new key is still returned.
- The old credential stays **rotating out**, with the Dashboard error in its
  last error. The owner sees it on the App page, and administrators see it
  in AI Portal → MCP credentials (filter by status `rotating_out`).
- The failure is audited and logged.
- Every connection sync retries the revoke once until it succeeds, logging
  each failure.

A key left rotating out because a rotation stopped before its new key was
minted is not revoked by sync, so the App never loses its only key.

### Drift

A key's desired policies change when a bundle is re-pinned, the App gains or
loses a server on the connection, or a pinned policy vanishes. AI Studio
evaluates that on the spot and on every sync:

- **Narrowing** (a policy removed, a consumption policy swapped) is applied
  immediately and audited.
- **Widening** (an access policy that grants a proxy the key did not reach)
  waits as `pending_widen` for an administrator to apply, unless the person
  who caused it may already execute on credentials.
- A **vanished policy** is dropped; a key left without an access policy is
  switched off rather than left open.
- Policies someone added to the key on the Dashboard are preserved,
  reported as external, and never removed.

Revoking deletes the key and verifies the deletion with a read. Where the
Dashboard [does not allow that](#dashboard-settings-for-keys), the key is
switched off instead.

### Servers without keys

OAuth 2.1, external OAuth, JWT, mTLS and keyless proxies are catalogued and
published like any other, but AI Studio does not broker access to them: they
cannot be attached to an App (the App builder does not offer them and the
API refuses the binding), the portal shows no **Build app** button for them,
and the detail page tells the user how to connect directly, with the
protected-resource metadata, authorization servers and scopes, or that no
credential is needed. Consequently the access report lists key-backed access
only.

## Registering a proxy from AI Studio

On a full-mode connection, Context management → MCP servers → **Register
MCP server** walks through:

1. the connection and the kind: a **remote MCP server** (the gateway proxies
   an existing MCP endpoint) or **REST API to MCP** (Tyk 5.15 and later turn
   the operations of a Tyk OAS API into MCP tools),
2. the proxy: name, listen path, the upstream server's base URL (the
   gateway strips the listen path and appends `/mcp` itself, so a pasted
   `/mcp` suffix is removed), an optional static upstream header and which
   of the server's tools the gateway lets through, or the source API and
   the operations to expose as tools with their names and descriptions,
3. consumer authentication (API key, OAuth 2.1 with its authorization
   servers, or keyless after an explicit confirmation), the deployment
   target, and the portal presentation, privacy score and whether to
   publish,
4. a review: AI Studio renders the definition, checks it against the
   connection and shows the masked document, the endpoint and any warnings
   before creating it. The Dashboard validates it on create (Dashboard 5.14
   persists `dryRun` requests instead of validating them, so AI Studio never
   sends any).

A proxy with API key consumer authentication gets
`server.authentication.stripAuthorizationData: true`, so the gateway does not
forward the client's Tyk key to the upstream MCP server. Every push from AI
Studio sets it again, even when the edited definition or the connection's
API template turns it off.

::: warning Proxies registered before AI Studio 2.4
Earlier releases set `stripAuthorizationData` only on Tyk Gateway
connections. An API key proxy registered on a Dashboard connection before 2.4
keeps forwarding the client's Tyk key to its upstream until it is pushed from
AI Studio once: open the server in Context management → MCP servers, leave
the **Definition** as it is and choose **Push to the Dashboard** (tick the
confirmation first if the proxy was created on the Dashboard). Pushing needs
a full-mode connection; on a connection in another mode, set
`server.authentication.stripAuthorizationData` to `true` on the proxy in the
Dashboard instead. Syncs only read from the Dashboard and do not change the
proxy.
:::

### Choosing the tools of a remote server

A remote proxy either allows every tool the upstream offers (including tools
it adds later) or only an allow-list; the gateway blocks every other tool.
**Discover tools** (also run when you choose the allow-list) makes AI Studio
call the upstream's `tools/list` at the same `/mcp` path the gateway will
use, with the upstream header you entered, and lists the tools with their
descriptions to tick. Names you typed before discovering stay selected, and
any the server does not offer are flagged so a typo is caught before the
proxy exists. Changing the URL or the credential drops the list.

AI Studio keeps the discovered tools with the server. A proxy that allows
every tool names none in its definition, so these are the tools the server
page lists and the key access editor offers; syncs keep them for as long as
the definition names no tools of its own. With an allow-list, the server
lists the allowed tools with the descriptions discovery found.

This is the only call AI Studio makes to an upstream MCP server. It runs
only from the administrator's wizard (it needs `mcp-servers` execute), goes
through the integration's URL policy with no internal-host exemption, caps
the response at 8 MB and the list at 1,000 tools, and never stores the
credential. When AI Studio cannot reach the upstream (an internal host, a
network only the gateway can reach), the wizard says why and you type the
tool names instead. Community submissions never trigger it.

The upstream header value travels to the Dashboard in the create request
and is stored nowhere in AI Studio. The definition AI Studio keeps masks it,
as it masks `upstream.authentication`, credential-looking headers added by
any request-header transform (global or per operation), and secret settings
under `server.authentication` (a JWT `source`, OAuth notification shared
secrets, introspection client secrets). The server page's editor works
on that masked copy: when a definition is pushed back, every masked value is
restored from the live document, the push is refused if the proxy changed
on the Dashboard since it was loaded, and a Dashboard-origin proxy needs an
explicit confirmation before AI Studio overwrites it.

Registering a server (or running tool discovery) with an upstream URL that
carries a credential in its query string (`?api_key=`,
`?token=`, `?key=`, `?sig=`, a presigned URL's `X-Amz-Signature` or
`AWSAccessKeyId`, `?jwt=`, `?private_key=`, ...) is refused: send it in the upstream auth
header, which AI Studio masks. An upstream URL whose query string does not
parse (a `;` separator or a bad `%`-escape) is refused too, because its
parameter names cannot be checked.

Deleting a Studio-registered proxy removes it from the Dashboard; keys that
would be left without access are revoked when the administrator says so.
Proxies created on the Dashboard can only be unpublished here.

## Community submissions

Portal users submit an **MCP server** through Contribute like a tool or a
data source, naming the connection, the upstream (or the source API), the
consumer authentication, a suggested listen path and, where the connection
knows tags, a deployment target. The upstream credential is encrypted at
rest and redacted in every response, including the reviewer's.

The reviewer can **validate on the Dashboard** (a dry run; AI Studio never
contacts the submitter's upstream), change the deployment target, and
approve. Approval is two-phase because creating a proxy is neither
transactional nor idempotent:

- On a **full** connection the proxy is created (or, on a retry, a proxy
  already tied to the submission or already on the listen path is adopted),
  the submission records the Tyk api id, and only then is it marked
  approved. The server belongs to the submitter, with the reviewer's privacy
  score, and can be published in the same step.
- On a **catalogue** or **broker** connection that accepts handoffs, a
  server is recorded as *awaiting the platform team*, administrators are
  notified and a `system.mcp_server.registration_handoff` event is
  published (deliverable through [webhooks](webhooks.md)). The server page
  offers the **handoff package**: the ready-to-`POST` definition, the policy
  shape, the submitter's contact and the steps. The credential is masked
  unless someone with `mcp-servers: execute` downloads the package with it,
  which is audited. When the platform team has created the proxy and a
  sync has imported it, the page lists candidates on the same name or listen
  path and **Link** moves ownership, privacy score, catalogs and the
  submission onto the imported server.

## Access report

Portal administration → MCP credentials has two tabs: the **minted keys** ledger (App,
connection, key hint, status, applied and external policies, drift, expiry,
with rotate, suspend, resume, revoke and apply-change actions) and the
**access report**, one row per App and MCP server the App holds a key for,
with the App's owner and the key behind it, filterable by connection,
server, user and App, with closed grants on request. Servers AI Studio does
not broker (OAuth, mTLS, keyless) never appear: nobody can attach them to an
App.

## MCP analytics

AI Studio does not proxy the MCP traffic of Tyk-managed servers, so it takes
the Tyk Gateway's own analytics records instead. Tyk Pump delivers them to
an ingest endpoint on AI Studio, which keeps the MCP calls and shows calls,
error rates, latency (p50 and p95), per-tool usage and per-App usage on the
MCP server's **Usage** tab, on the App pages (admin and portal) and in the
Dashboard's MCP traffic panel. It works for Dashboard and OSS Gateway
connections alike.

### Prerequisites

- Tyk Gateway 5.14 or later with `enable_analytics: true`.
- The MCP proxy must have traffic logs enabled
  (`x-tyk-api-gateway.middleware.global.trafficLogs.enabled: true`). Proxies
  AI Studio registers have it; proxies created by the platform team record
  nothing until they enable it.
- Tyk Pump 1.16 or later.

### Ingest token

On the Tyk connection's **Analytics** section, generate an ingest token. It
is shown once; AI Studio stores only its hash. Tyk Pump sends it as
`Authorization: Bearer` with every batch. Rotating it stops the old token at
once; revoking it stops ingest for the connection. The section also shows
when the last batch arrived and what the last 24 hours brought (records
stored, calls to APIs that are not MCP servers on this connection, calls no
App could be attributed to), and has copyable Pump configurations.

Managing the token needs the `write` action on `tyk-connections`.

The token belongs to one connection: records are matched only against that
connection's MCP servers. Records of other APIs are counted and dropped.

### Tyk Pump with the http pump

Once your Tyk Pump has the `http` pump, add it to `pump.conf`:

```json
{
  "dont_purge_uptime_data": true,
  "pumps": {
    "http": {
      "type": "http",
      "timeout": 30,
      "omit_detailed_recording": true,
      "meta": {
        "url": "https://studio.example.com/api/v1/ingest/tyk-analytics",
        "headers": { "Authorization": "Bearer INGEST_TOKEN" },
        "mcp_only": true,
        "gzip": true,
        "batch_size": 500,
        "max_retries": 8
      }
    }
  }
}
```

`mcp_only` sends only MCP records; without it (or a `filters.api_ids` list)
every API's records travel to AI Studio and are dropped on arrival.
`omit_detailed_recording` keeps raw requests and responses out of the
batches. Keep `dont_purge_uptime_data: true` (a top-level `pump.conf`
setting) unless you run an uptime pump: without it, Tyk Pump fails at start
looking for MongoDB.

Pump drains Redis as it reads, so a batch it gives up on is lost. When AI
Studio can't be reached (a restart or upgrade of a single replica), the
http pump retries a batch `max_retries` times with a backoff that doubles
from half a second, within the pump `timeout`: with `max_retries: 3` that
covers about 3 seconds of outage, with `max_retries: 8` up to the 30-second
`timeout`. For longer outages, run several AI Studio replicas behind the
ingest URL.

### Tyk Pump 1.16 with Vector (bridge)

Until the `http` pump is available, use the stdout pump and let Vector post
its output:

```json
{
  "pumps": {
    "stdout": {
      "type": "stdout",
      "omit_detailed_recording": true,
      "meta": { "format": "json", "log_field_name": "tyk-analytics-record" }
    }
  }
}
```

Set `dont_purge_uptime_data: true` in `pump.conf` unless you run an uptime
pump; Tyk Pump otherwise fails at start looking for MongoDB.

`vector.toml`, with `MCP_INGEST_URL` set to
`https://studio.example.com/api/v1/ingest/tyk-analytics` and
`MCP_INGEST_TOKEN` to the ingest token:

```toml
# Pump's container output. On Kubernetes use a kubernetes_logs source with an
# extra_label_selector for the Pump pods instead.
[sources.pump]
type = "docker_logs"
include_labels = ["com.docker.compose.service=pump"]

# Keep only analytics records of MCP traffic.
[transforms.mcp_records]
type = "remap"
inputs = ["pump"]
drop_on_error = true
drop_on_abort = true
source = '''
parsed = object!(parse_json!(string!(.message)))
record = object!(parsed."tyk-analytics-record")
if record.mcp_stats.is_mcp != true { abort }
. = record
'''

# A JSON array of records per request, bearer token, gzip.
[sinks.studio]
type = "http"
inputs = ["mcp_records"]
uri = "${MCP_INGEST_URL}"
method = "post"
compression = "gzip"
encoding.codec = "json"
auth.strategy = "bearer"
auth.token = "${MCP_INGEST_TOKEN}"
batch.max_events = 500
batch.timeout_secs = 5
request.retry_attempts = 5
```

Vector reads the Pump's output from the moment it attaches: output written
while Vector is down is lost, because Pump has already drained Redis.

### What the endpoint answers

| Status | Meaning | Pump behaviour |
|---|---|---|
| 202 | Batch taken; the body counts accepted, stored, non-MCP, unknown-API and unattributed records | done |
| 401 | Token missing, wrong or revoked, or the connection is disabled | batch dropped |
| 400 / 413 / 415 | Not a JSON array; over 16 MiB (also after gzip) or 5000 records; unsupported encoding | batch dropped |
| 429 / 503 | Over 20 batches a second for the connection; AI Studio busy | retried |
| 404 | Community Edition, or the integration is disabled | batch dropped |

### Attribution

A call is attributed to an App when its key is one AI Studio minted for the
App on this connection (matched by the key hash the Gateway records, or the
key itself on a Gateway with `hash_keys` off), or, failing that, when the key
alias names an App holding a key on this connection. OAuth, JWT, mTLS and
keyless servers are not brokered, so their calls are counted per server
only. AI Studio stores no API keys, request or response bodies or client
addresses.

Portal users see the MCP usage of their own Apps only. The admin views need
the `read` action on `analytics`.

### Known limits

- Delivery is at least once: records carry no id, so a retried batch can be
  counted twice.
- Records Pump drains while AI Studio is unreachable for longer than the
  http pump's retries cover (about 3 seconds with `max_retries: 3`, at most
  the pump `timeout`) are lost. See [Tyk Pump with the http pump](#tyk-pump-with-the-http-pump).
- The error rate counts HTTP errors and the JSON-RPC errors the Gateway
  detects (in the first 64 KiB of the response). A tool's `isError` result,
  and on Gateway 5.15 an upstream server's own JSON-RPC errors, arrive as
  successful calls.
- Gateway 5.15 writes no record for a call refused by the key's MCP access
  rights, so tools blocked by key access do not appear. Gateway 5.16 records
  them, as errors. Calls refused for a missing or bad key are recorded,
  without an App.
- REST-to-MCP proxies report no upstream latency; use the total.
- Calls that arrive after their server was deleted are counted as unknown
  APIs and dropped.

## Permissions

| Resource | Group | Actions | Notes |
|---|---|---|---|
| `tyk-connections` | Settings | read, write, delete, execute | execute: activate, disable, probe, sync now. Sensitive and privileged. |
| `mcp-servers` | Context management | read, write, delete, execute, publish | write: presentation, catalogs, bundle; publish: portal visibility; execute: register, discover an upstream's tools, push, link, create policies, download a handoff with the credential. |
| `mcp-credentials` | AI Portal | read, write, delete, execute | execute: mint, rotate, suspend, resume, revoke, apply a widening change. Sensitive and privileged. |

Portal actions (binding servers, minting a key for one's own App) are
checked by ownership and team visibility, not by roles.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `TYK_MCP_ENABLED` | `true` | Master switch (can only disable the feature). |
| `TYK_MCP_SYNC_MIN_INTERVAL` | `60s` | Floor for every connection's sync interval. |
| `TYK_MCP_REQUEST_TIMEOUT` | `10s` | Dashboard reads; writes get three times this. |
| `TYK_MCP_RATE_LIMIT_PER_SECOND` | `10` | Outbound requests per connection. |
| `TYK_MCP_ALLOWED_HOSTS` | empty | Dashboard, MDCB and upstream MCP hosts (for tool discovery) allowed (exact or `.suffix`); empty means any public host. A host named exactly may be internal. |
| `TYK_MCP_DENIED_HOSTS` | empty | Hosts always refused. |
| `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR` | `true` | Four-eyes on connection activation: the creator cannot activate. `false` lets one administrator do both. |
| `TYK_MCP_SYNC_RUN_RETENTION` | `720h` | How long sync run records are kept. |

`TYK_AI_SECRET_KEY` must be set: connection tokens, MDCB secrets, unhashed
key ids and submitted upstream credentials are encrypted with it, and the
integration refuses to run without it.

Dashboard and MDCB URLs go through the same URL policy as webhook targets:
`http`/`https` only, no credentials in the URL, internal ranges and
`localhost`/`.local`/`.internal` refused unless the connection's
**allow internal host** flag is set, re-checked against the resolved
address on every connection. The flags (Dashboard or Gateway hosts, and
MDCB) let AI Studio's own probe, sync and gateway calls reach an internal
address, so only an administrator may set or clear them, as on every other
asset. While a flag is on, only an administrator may change the URLs it
covers (the Dashboard URL and gateway node URLs, or the MDCB URL): anyone
else is refused with a 403, so the exemption cannot follow the connection to
a new host.
Tool discovery uses the same policy without that flag: an upstream on an
internal address must be named exactly in `TYK_MCP_ALLOWED_HOSTS`, and once
that variable is set, upstream hosts need to be listed alongside the
Dashboards.

## Local development

With the dev stack remapped so it can coexist with a Tyk Dashboard on port
3000 (`FRONTEND_PORT=3100 STUDIO_PORT=8090 make dev-ent`), create a
connection to `http://host.docker.internal:3000` with the Dashboard user's
access key, mode `full`, **allow internal host** on, and a gateway base URL
of `http://localhost:8080`. The probe should report MCP support and, on a
5.14 Dashboard, no REST-to-MCP support. Register a remote proxy that points
at an MCP server reachable from the gateway container, pin a bundle, publish
it, add it to a catalog a team is granted, and as a portal user build an App
with it and take a key:

```bash
npx mcp-remote http://localhost:8080/<listen-path>/mcp \
  --header "Authorization: <key>"
```

## Limitations

- AI Studio's chat and agents do not consume Tyk-managed MCP servers yet;
  the integration covers discovery, access and registration.
- One bundle per server; consumption tiers per server are a follow-on.
- The minimal policy creator writes plain access rights. Tyk's per-primitive
  policy fields for MCP are documented, but a Dashboard 5.14 rejects or drops
  them, so primitive-level rules are made on the Dashboard.
- Key rotation has no grace window: the old key stops when the new one is
  shown. If the Dashboard refuses the revoke, the old key keeps working
  until a sync revokes it (see [Minting](#minting)).
