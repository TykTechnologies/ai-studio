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

### Tyk 5.17 features

The probe also reports four MCP features that came with Tyk 5.17. AI Studio
offers a setting for one only while the last probe found it.

| Shown on the connection | What it allows |
|---|---|
| Token exchange with actor tokens | [Delegation](#upstream-identity): the upstream sees the user and the agent. |
| MCP aggregators | [One endpoint for an App's servers](#one-endpoint-for-an-app-s-servers). |
| Remote tool overrides | [Renaming a remote server's tools](#tool-names-and-descriptions). |
| MCP 2026-07-28 | New proxies are written for this MCP revision instead of 2025-11-25. |

On a Dashboard connection the features are read from the Dashboard's MCP
schema. On a Tyk Gateway connection they follow the nodes' versions. One known
gateway older than 5.17 turns all four off, because it could not serve the
proxy. A gateway whose version cannot be read makes them `unverified`, which
also hides the settings.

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

AI Studio checks both settings when you probe a connection and during syncs:
once a day while keys can be changed, otherwise once an hour. It needs an MCP
proxy on the Dashboard for that. The check creates a key named
`ai-studio-probe` that is switched off, tries to change it, and deletes it. If
it cannot be deleted, it expires within the hour. While the Dashboard refuses
to let AI Studio change keys, the connection page shows a warning that names
the settings.

An [agent](./agent-identity.md) gets a key on a Dashboard connection only if
the check shows that AI Studio can switch the key off again.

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

For [OAuth 2.1](#oauth-2-1-consumer-authentication), the template can also set the
default token audience: the first entry of `allowedAudiences` in its `jwtAuth`
security scheme takes the place of the proxy's endpoint URL. All OAuth 2.1
servers registered on the connection without a token audience of their own then
share it, and a token for one can work at another. Set a token audience for each
server instead.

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

## Who governs access

Each MCP server shows who decides about access to it. You see it in the server
list and on the server's page, and in the portal on the catalog page and the
App page.

| Label | API value | Meaning |
|---|---|---|
| **Access managed by AI Studio** | `studio` | The gateway accepts only keys AI Studio issues for Apps. |
| **Access managed by your identity provider** | `idp` | The gateway accepts tokens from an identity provider. They are granted and revoked there, not in AI Studio. If the server also accepts keys AI Studio issues, those are revoked in AI Studio. |
| **Access managed outside AI Studio** | `external` | At least one way in is controlled by neither: no authentication, mTLS, HMAC, a custom plugin, or a key AI Studio does not issue. |

AI Studio works this out from the proxy's authentication. A proxy that accepts
several schemes is as weakly governed as its weakest one: `external` before
`idp` before `studio`. A key counts as AI Studio's only when AI Studio can
mint it: the connection is in broker or full mode, and the server has an
access policy pinned (on a Tyk Gateway connection no policy is needed).

In the API this is `governance` on an MCP server, with `mode` and, for `idp`,
`issuers`.

When you suspend or revoke an [agent](./agent-identity.md#suspend-and-revoke),
the confirmation lists the servers it can reach that AI Studio does not
govern, with their issuers. The action does not stop every way to those
servers. Revoke the agent at the identity provider too. Tokens that were
already issued or exchanged stay valid at the gateway until they expire.

## Policy bundles and keys

Tyk policies are templates: a key carries policy ids, and Tyk applies the
policies' access rights and limits at request time. AI Studio never creates
a policy per App. Instead an administrator pins a **bundle** on each MCP
server, in the spirit of the Tyk Developer Portal's products and plans:

- exactly one **access policy** whose access rights name the proxy
  (unpartitioned, or carrying the `acl` partition), and
- any number of **consumption policies** carrying the `rate_limit` and/or
  `quota` partitions. On Tyk 5.15.1 a `tools/call` counts as 3 requests and a
  `ping` as 2, for rate limits and quotas alike. On 5.17 each counts as 1.

A key minted for an App carries the bundles of every MCP server the App uses
on that connection, and [each server's plan applies to that
server](#each-server-s-own-limit). When a pinned policy is edited on the
Dashboard, the next sync brings the keys in step where that is needed. A
policy with the `per_api` partition cannot be pinned next to anything else,
which is Tyk's own rule.

On a full-mode connection the **Create policy** button on the server page
writes a partitioned access or consumption policy to the Dashboard, tagged
`studio-managed`, and pins it in the same call. Those policies can be edited
from AI Studio; policies created elsewhere are linked to the Dashboard.

### Each server's own limit

An App's key can reach several MCP servers, each with a plan of its own. Each
server gets its own rate limit and quota:

- A rate limit or quota in the server's **access policy** comes first.
- The server's **consumption policies** (its plans) fill in what the access
  policy does not set. With several plans, the strictest counts. The server's
  page says when a plan has no effect.

A consumption policy names no API, so Tyk applies it to the whole key. Where
that would give a server another limit than its own, AI Studio adds a policy
to the key that names only this server, grants nothing and states the
server's rate limit and quota. In the Dashboard you recognize these policies
by the name `AI Studio limit for ...` and the tag `ai-studio-limits`. Apps with
the same server and the same limit share one. AI Studio makes them, and deletes
those that no key has needed for some time. Don't edit them, and don't add them
to keys yourself. They cannot be pinned.

AI Studio needs a **full-mode** connection to make these policies. In broker
mode, the strictest plan on the key counts for all its servers without a limit
in their access policy.

**When a server cannot get its own limit:**

- If something new would give a server *more* than its own limit, AI Studio
  refuses a new key or a changed bundle with the reason, and does not add a new
  server to the key. It does the same if a server *could* get more because its
  limit cannot be worked out, for example for the two causes below.
- If a server only gets a *stricter* limit, or a key in use can no longer give
  every server its own, the key keeps working and shows a lasting message that
  starts with "Limits:" under
  **Portal administration → MCP credentials**. App owners read in the portal that not every
  server has its own limit.
- If AI Studio cannot read a policy on an App's key, or cannot read the key
  itself when it has policies from outside AI Studio, the bundles of all servers
  on that key cannot be changed. This also affects other Apps that use those
  servers. The message names the App and the reason. You can always save a
  bundle unchanged. If the policy is in the bundle itself, you can take it off,
  unless something else on the App's key cannot be read either. Otherwise
  correct the policy on the Dashboard, or take it off the key there, and run a
  sync.

Two common causes for a limit that is not the server's own:

- **Two servers share one access policy.** Tyk then counts the calls to both
  together. With different limits, give each server its own access policy.
- **No plan is the strictest.** 10 calls a minute and 20 calls a day cannot be
  ranked: each is stricter over another period. Use plans that can be.

**What happens to the used quota** on a Dashboard connection:

| Change | Used quota |
|---|---|
| A server joins or leaves the key | Servers that stay on the key keep the quota already used if none of their limits changes. In broker mode, a stricter plan that joins or leaves changes the limits of the others too, and the used quota of the whole key can start again. |
| A server's plan is edited | Kept. If you edit the plan in AI Studio, the new limit applies right away, unless a message says that AI Studio is still checking keys. If you edit it on the Dashboard, it applies with the next sync at the latest. |
| A server gets another plan | Kept if the key then has a new policy that AI Studio made for the limit. Otherwise the used quota of the whole key can start again. That happens in broker mode, when the server is the App's only one, and when it gets the plan another server on the key already has. |
| A key is suspended and resumed | Kept. If the key has policies from outside AI Studio and their order is no longer known, the key gets the strictest plan that AI Studio can read, and its used quota may start again. |
| AI Studio cannot tell how new the key's policies are, for example after a failed write | Starts again. |

Tyk counts a key with one server differently from a key with several. When a
key goes from one server to several, or back, an App can therefore use up to
twice its quota in that period. Further changes don't add to this. Connections
to a [plain Gateway](./tyk-oss-gateway-mcp.md#keys-carry-their-rights) aren't
affected; how they count is described there.

When a rate limit changes, other keys with the same server and limit can get a
fresh rate window. Their quotas are not affected.

**Deleting a connection** also deletes the policies AI Studio made for limits
there. A policy stays when it now grants access or no longer has AI Studio's
tags; any other edit doesn't keep it. The policies also stay when a key may
still be on, when AI Studio may no longer write policies there, or when Tyk
cannot be reached. The page lists what is left. In the API,
`DELETE /api/v1/tyk-connections/{id}` then answers 200 with
`policies_left_at_tyk`, and otherwise 204.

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

An App has at most one live key per connection. Only during a rotation does the
old key still exist next to the new one, until AI Studio revokes it. An agent is
an App, so it has its own key, never its owner's. The alias is `app:<app id>` after the prefix in
the connection's key defaults, and that is how the key appears in Tyk's
analytics.

The plaintext is never stored. AI Studio keeps the key hash (and, on a
Dashboard that runs unhashed keys, the plaintext id encrypted at rest,
because that is the only way to update or delete such a key). Administrators
can mint on a user's behalf, rotate, suspend, resume and revoke from
Portal administration → MCP credentials; every one of those is an `execute`
action on the `mcp-credentials` resource.

Only an **active** key can be rotated. Rotating a suspended key would mint an
active one and lift the suspension, so AI Studio refuses it with "resume it
first". If minting the new key fails, the old key keeps its status. If the new
key is minted but the old one can't be revoked on the Dashboard:
- The new key is still returned.
- The old credential stays **rotating out**, with the Dashboard error in its
  last error. The owner sees it on the App page, and administrators see it
  in Portal administration → MCP credentials (filter by status `rotating_out`).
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
  Only the new servers wait. New limits and tool rules of the servers the key
  already has, and removals, are applied meanwhile. If the App has no other
  server left on the key, the key is switched off until the approval.
- A **vanished policy** is dropped; a key left without an access policy is
  switched off rather than left open.
- If an access policy is deleted in Tyk and its replacement waits for approval,
  a key with no other access policy is suspended until an administrator
  approves it.
- Policies someone added to the key on the Dashboard are preserved,
  reported as external, and never removed.

### Suspending, resuming and revoking

A key follows its App. AI Studio changes the key at Tyk in the same request and
reads it back to confirm the change.

| In AI Studio | Key at Tyk |
|---|---|
| App deactivated, its credential switched off or deleted, its owner disabled or deleted, or the agent [suspended or revoked](./agent-identity.md#suspend-and-revoke) | Switched off. The same key comes back when the App can be used again. A revoked agent's key stays off. |
| App deleted | Revoked. |
| Key suspended by an administrator, or its connection disabled | Switched off. An administrator resumes each key under **Portal administration → MCP credentials**, once the connection is active. |
| Key revoked | Deleted. Where the Dashboard [does not allow that](#dashboard-settings-for-keys), switched off for good. |

A resumed key gets the access it should have now, not what it had before. If
no access policy is left, or the new one waits for approval, the key stays off
and comes back by itself once it has access.

**Switch a key on where it was switched off.** A key that AI Studio switched off
and somebody switches on in the Tyk Dashboard is switched off again at the next
sync (every 5 minutes by default). Resume the key, App or agent in AI Studio
instead. A key that was only ever switched off in the Dashboard can be switched
on there, as long as its App can be used.

**If Tyk is slow or refuses.** When you take access away, the AI Studio keys and
OAuth tokens of all the Apps concerned are off before AI Studio waits for Tyk.
One change waits for up to 30 seconds in total, however many Apps it switches
off: disabling or deleting a user, archiving a project, or a bulk action on
Apps. What is not done by then, or is refused, is tried again at every sync:
every 5 minutes by default, and after a failed sync in twice the connection's
interval, at most 30 minutes. Until that succeeds the key may still work. This
is how you see it:

- **A key that should follow its App** but could not be switched off is still
  shown as active, with the error.
- **Suspended and revoked keys** that Tyk has not confirmed to be off show
  **not yet switched off at Tyk** under MCP credentials. In the API,
  `tyk_confirmed` is `false`, and `last_error` gives the reason if it is known.
- **A refused revoke** is an error. The key keeps its status with
  `revoke_mode` `requested`, cannot be resumed, and is revoked by the first
  sync that can.
- **A refused suspend of a single key** is an error too, but AI Studio does not
  try it again: the key stays active. Correct the cause and suspend it again.
- **A connection** cannot be disabled while one of its keys cannot be switched
  off. Its other keys are suspended by then and stay so: resume them under MCP
  credentials if you keep the connection active. A connection also cannot be
  deleted while a revoked key is not confirmed to be off, unless you delete it
  with force. AI Studio then no longer looks at that key.
- **App owners** see in the portal that a key may still work. Hosts, addresses
  and paths are shown to administrators only.

**Keys AI Studio leaves alone.** AI Studio changes or deletes a key only if its
metadata still has the `studio_credential_id` it wrote. Without it, the
credential shows an error, and you have to delete the key in Tyk.

**Keys AI Studio can no longer read.** Where Tyk does not hash keys, the stored
key id cannot be decrypted after `TYK_AI_SECRET_KEY` was changed. Delete the
key in Tyk, choose **Revoke** and confirm that you have deleted it. AI
Studio then closes the credential without asking Tyk and records that in the
audit trail. In the API, send `{"key_deleted_in_tyk": true}` to
`POST /api/v1/mcp-credentials/{id}/revoke`; for any other key this is refused
with 409.

### Servers without keys

OAuth 2.1, external OAuth, JWT, mTLS and keyless proxies are catalogued and
published like any other, but AI Studio does not broker access to them: they
cannot be attached to an App (the App builder does not offer them and the
API refuses the binding), the portal shows no **Build app** button for them,
and the detail page tells the user how to connect directly, with the
protected-resource metadata, authorization servers and scopes, or that no
credential is needed. Consequently the access report lists key-backed access
only.

## One endpoint for an App's servers

With Tyk 5.17, an App can have an **aggregator** on a connection: one MCP
endpoint that offers the tools of the App's servers there. It is off by
default. The App's owner turns on **One MCP endpoint for this app's servers
(aggregator)** on the App's page in the portal.

It needs a full-mode connection that supports MCP aggregators. The client uses
the App's own key for the connection, at `/app-<app id>-mcp/` on the gateway.

- **What is in it:** the App's servers on that connection that AI Studio can
  mint a key for, each with only the tools the App's key may call. Servers it
  leaves out are listed with the reason. An App with more than 50 such
  servers on the connection cannot have an aggregator there.
- **Tool names:** each tool is listed as `<server slug>__<tool>`.
- **MCP version:** Tyk's aggregators speak MCP 2026-07-28 only, and offer tools
  only. The tools of a remote server that does not support that version are
  missing.
- **The server's address:** a remote server you register in AI Studio must
  answer at an address that ends in `/mcp`. If you register
  `https://host/base`, that is `https://host/base/mcp`. The tools of a server
  that answers only at `https://host/base` don't work in an aggregator.
  See [How AI Studio changes a server's proxy](#how-ai-studio-changes-a-server-s-proxy).
- **Limits:** all servers in the aggregator share one rate limit and one
  quota, the strictest of theirs. A server without a limit shares them too.
  On a Dashboard connection, a limit for the whole key that somebody added in
  Tyk counts for each server without a limit in its access policy. So does
  every plan on the key, also that of a server outside the aggregator, as long
  as AI Studio cannot make policies for limits on the connection, such as in
  broker mode. If two of
  them cannot be ranked, such as 100 calls a day and 1,000 a month, the
  aggregator's limit is at least as strict as each.
  Calls through the aggregator count separately from direct calls, so an App
  can use its allowance once directly and once through the aggregator.
  On a Dashboard connection, the first time you turn the aggregator on for an
  App with one server can also start a second count for direct calls.
  On a Tyk Gateway, the aggregator has a separate quota count for each rate. If
  a change to an App's servers changes the aggregator's rate, calls through it
  start a new count; going back to the earlier rate continues the earlier
  count.

  If you change the App's servers or its servers' limits, its keys or its
  aggregator while the connection is being synced, or while another such change
  is being made, a key can be without the aggregator until a sync adds it
  again. **Sync now** on the connection starts one right away.
- **Allowed and blocked tools** of the servers' access policies apply in the
  aggregator as well. So do the limits and tool rules of policies you add to
  the key on the Tyk Dashboard, from the next sync.
- **Servers it cannot take:** a server is left out if its policies limit
  single tools, methods or endpoints, if its access policy has rules an
  aggregator cannot apply, or if a limit of its own cannot be ranked against
  the others: one in its access policy, or on a Tyk Gateway connection its key
  access. These are left out too, and you can still call them directly:
  - A server that needs more than the App's key, such as a client certificate
    or an HMAC signature.
  - A server with a custom plugin, a plugin bundle or a virtual endpoint, or
    one that uses data from the caller's key or request, such as `$tyk_meta`.
  - An internal server, or one with versions in Tyk.
  - A server with a setting in Tyk that AI Studio does not know.

  The App page lists each server that is left out, with the reason. If AI
  Studio could not read something about a server, the server comes back with
  the next sync that can. A server that an administrator has to prepare joins
  [once that is done](#how-ai-studio-changes-a-server-s-proxy). After any other
  reason, choose **Save again** once it no longer applies.
- **Policies AI Studio cannot read:** if the key has a policy from the Tyk
  Dashboard that AI Studio cannot read, or a `per_api` one, the key cannot use
  the aggregator. The App page names the policy. Sync the connection or take
  the policy off the key.
- **Tyk Gateway connections:** AI Studio owns the entries it writes on its
  keys. Changes made there by hand are overwritten and do not apply through
  the aggregator.
- **Changing limits or tool rules:** a change in AI Studio applies at once, and
  one made on the Dashboard at the next sync. If many keys have the policy, AI
  Studio may still be checking them when you get the answer, and says so.
  Servers already in the
  aggregator get more tools the same way; you don't need to save it again.
  Normally the aggregator allows more only after the App's key does.
- **Custom domains:** the aggregator has its own address, on the default domain.
  A server with a custom domain can also be called through it there.
- **Several Gateway nodes with shared storage:** a node that missed a reload and
  that AI Studio cannot reach keeps the aggregator it had, until it reloads or
  a sync reaches it.
- **Changes made in Tyk:** AI Studio owns the aggregator's definition and its
  policy. A sync undoes changes someone made to them in Tyk.
- **Dashboard template:** if the connection has a template, it also applies to
  the aggregator. A template with a setting that would change who may call the
  aggregator or what counts, such as one that skips quotas, is refused, and
  the App page names the setting. While the template is refused or cannot be
  read, an aggregator that is already as it should be keeps working. One that
  would allow more than the key is switched off until the template is fixed.
- **If a change cannot be written:** the App page shows a message, and AI
  Studio tries again at every sync. Until then:
  - If the key cannot be written, it keeps its old limits and tools for direct
    calls. The aggregator allows only what is in both the old and the new
    ones, and you cannot save it.
  - If the aggregator cannot be written, the key keeps it only if Tyk shows
    that it allows no more than the key. Otherwise AI Studio switches it off
    in Tyk and takes it off the key. An aggregator that is switched off offers
    nothing on every connection type. The next sync that succeeds switches it
    back on.
- **Rotating a key:** the old and the new key share the aggregator. Until the
  old key is revoked, the aggregator can allow it what only the new key has.
  If the revoke fails, every sync tries it again.
- **Adding a server:** choose **Save again** on the App page. A server the App
  gains does not join by itself. If it is waiting for an administrator to add
  it to the App's key, it can join only after that.
- **Removing a server:** a server the App's key no longer reaches leaves the
  aggregator at once, and so does a tool. If the aggregator cannot be updated,
  the key loses it instead. If the key cannot be updated either, it keeps what
  it had until a sync succeeds.
- **Different deployment targets:** the aggregator is loaded wherever any of
  its servers is, and reaches only the servers loaded on the same gateway.
- **`per_api` policies:** the aggregator cannot be used with a server that has
  a `per_api` policy pinned.
- **Turning it off**, or deleting the App, removes the aggregator from Tyk.

### How AI Studio changes a server's proxy

Tyk's aggregator calls a server at its listen path. Before a remote server can
join its first aggregator, AI Studio therefore has to move `/mcp` from the
proxy's endpoint into its listen path and upstream URL in Tyk. This applies to
servers you registered in AI Studio and to servers linked to a submission.

The change affects every App that uses the server, so it takes the
`mcp-servers: execute` permission in the server's workspace. Owning an App is
not enough. There are two ways to make it:

- **On the server's page:** Context management → MCP servers → the server →
  **Prepare for aggregators**. The button is there only if the server needs the
  change and AI Studio can make it. In the API, use
  `POST /mcp-servers/{id}/prepare-aggregator`.
- **With a save:** if you have the permission and save an App's aggregator, AI
  Studio prepares the App's servers in the same step.

If an App's owner without the permission saves the aggregator, a server that is
not prepared is left out with the reason "An administrator has to prepare this
server for aggregators". Once it is prepared, it joins the aggregator at once or
at the next sync, and the owner doesn't need to save again. If none of the App's
servers is ready, the aggregator is not saved, and the owner saves it again
later. A sync never prepares a server.

- **Clients:** the URL that AI Studio shows stays the same, and so do the
  server's tools, limits and credentials. Calls to the listen path without
  `/mcp` get a 404 from then on.
- **It stays:** the change applies to all Apps that use the server. AI Studio
  does not undo it when the server leaves the aggregator or the aggregator is
  turned off. The audit log has it as **Change MCP proxy for an aggregator**,
  with the person who made it.
- **A save that prepares servers can take longer:** AI Studio changes the
  proxies one after the other, which can take a second or more per server on a
  Tyk Gateway connection. After 20 seconds the save goes on without the servers
  that are not prepared yet. Save the aggregator again to prepare and add them.
- **If the change cannot be made now:** Tyk refuses it, the proxy was edited in
  Tyk since the last sync, the proxy or the policies cannot be read, or a sync
  is running. AI Studio shows the reason, and a save leaves the server out. No
  sync tries to prepare the server again: save the aggregator again, or use
  **Prepare for aggregators**. If the proxy was edited in Tyk, sync the connection first.
  On a Tyk Gateway connection, AI Studio may already have stored the change when
  no node took it. The next sync then writes it to the nodes, and the server
  joins after that.

AI Studio does not change a proxy, and leaves the server out, if:

- the proxy was made in Tyk and is not linked to a submission;
- it has more endpoints than `/mcp`, or `/mcp` takes no POST;
- another MCP server has the listen path it would get;
- it has a setting that can change where calls go, such as load balancing,
  service discovery, a URL rewrite or a rule for the `/mcp` endpoint;
- a policy on the Tyk Dashboard has rules for single paths of the server.

Direct calls to such a server work as before.

::: warning Keys made outside AI Studio
AI Studio checks the policies for path rules, but not the keys. If a key that
was made outside AI Studio has a rule of its own for the path `/mcp` on the
server, the rule no longer matches after the change. Check such keys before you
prepare the server.
:::

### Identity and API

::: warning The caller's identity stops at the aggregator
This is a Tyk limitation. The aggregator does not pass the caller's
identity on to the servers behind it, and does not run their token exchange.
Call a server that needs the caller's identity directly.
:::

Aggregators are not listed as MCP servers. In the API, use
`PUT /common/apps/{id}/mcp/aggregators/{connectionId}` with
`{"enabled": true}` or `{"enabled": false}`.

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
3. consumer authentication (API key, [OAuth 2.1](#oauth-2-1-consumer-authentication)
   with its authorization servers, or keyless after an explicit
   confirmation), the [upstream identity](#upstream-identity), the deployment
   target, the portal presentation, privacy score and whether to publish, and
   [advanced overrides](#advanced-overrides),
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
connections, so an API key proxy registered on a Dashboard connection could
forward the client's Tyk key to its upstream. What happens after the upgrade
depends on the proxy:

- **Created by AI Studio, on a full-mode connection:** the next sync sets it.
  The audit trail records *Client key stripping restored on MCP proxy*. If the
  write fails, the sync run shows the error and the next sync tries again.
- **Created on the Dashboard:** syncs leave it alone. Open the server in
  Context management → MCP servers, leave the **Definition** as it is, tick
  the confirmation and choose **Push to the Dashboard**.
- **On a connection in another mode:** AI Studio does not write to it. Set
  `server.authentication.stripAuthorizationData` to `true` on the proxy in
  the Dashboard.
:::

### OAuth 2.1 consumer authentication

With OAuth 2.1, clients bring a token from your authorization server, and Tyk
validates it as a signed JWT. AI Studio sets the validation up from what the
authorization server publishes.

| Field | Meaning |
|---|---|
| Authorization servers | The issuer URLs, comma separated. At least one. |
| Scopes | Optional. When set, the gateway checks the token's scopes. |
| Token audience | The audience Tyk requires in each token. Default: the proxy's endpoint URL, or the one the connection's API template sets. Set it when your authorization server puts another audience in its tokens. |
| Access policy ID | The Tyk policy a validated token gets. Administrators only. Left empty, AI Studio creates one that grants only this proxy, and deletes it with the proxy. |

AI Studio reads each authorization server's metadata (RFC 8414, else OpenID
Connect discovery) and its signing keys. It refuses to register the proxy
when:

- the metadata names another issuer than the URL you entered;
- there is no `jwks_uri`: the server issues opaque tokens, which Tyk cannot
  validate here;
- it publishes an HMAC (`HS*`) key;
- the keys belong to more than one algorithm family (RSA and ECDSA), because
  a proxy has one signing method;
- no audience is known: set the connection's public gateway base URL, or a
  token audience.

These requests follow the URL policy under [Configuration](#configuration).
An authorization server on an internal address must be named exactly in
`TYK_MCP_ALLOWED_HOSTS`.

**Protected resource.** AI Studio publishes the proxy's endpoint URL as the
`resource` in the proxy's OAuth metadata, whatever the token audience is. A
`resource` that you set yourself, in a template or in the Dashboard, stays. MCP
clients compare it with the URL they called, so a different value stops them
from signing in. Tyk does not accept tokens for it unless it is also the token
audience.

**Your own policy.** AI Studio binds the policy you name and never edits it. It
cannot grant a proxy that did not exist yet, so add the new proxy to the
policy's access rights in the Dashboard. Until then Tyk refuses every token,
and AI Studio shows a warning.

**Changing it later.** A push cannot change the proxy's OAuth 2.1 settings,
authorization servers, token audience or security requirements. Delete the proxy
and register it again. Two other changes do affect which tokens it accepts: the
upstream token exchange and the endpoint URL.

*Token exchange:* a push can [accept the upstream's
audience](#accept-tokens-for-the-upstream-s-audience), and takes it out when it
turns token exchange off or changes its audience.

*Endpoint URL:* with a new listen path or custom domain, the proxy publishes its
new endpoint URL.
If the old one was the token audience, as it is by default, Tyk requires the new
one from then on and refuses tokens for the old one; the preview says so. Any
other audience stays. The push is refused if another MCP server uses the new
URL, for example as its endpoint or token audience, or if the proxy's own token
exchange targets it. If the endpoint URL is the token audience, a push also
cannot move it to a host other than its present one and those of the
connection's gateway URLs. To use another domain, delete the proxy and register
it again with that domain. With [Microsoft Entra ID](#sign-in-with-microsoft-entra-id),
add the new URL as an Application ID URI.

**Proxies from earlier releases.** An OAuth 2.1 proxy AI Studio registered
before 2.4 has no token validation, so Tyk refuses every external token on it.
The next sync adds it on a full-mode connection, and so does a push. Until
then the server's page says *Token validation: not set*.

**The client's token stays at the gateway.** AI Studio adds the request header
`Connection: Authorization` to the proxy, unless Tyk [exchanges the
token](#upstream-identity) on every call. Tyk then checks the token and leaves
it out of the request to the MCP server. A REST API exposed as an MCP server
does not get the header, because Tyk sends no client token there. AI Studio
sets the header when it registers or
pushes a proxy, and in the definition of a handoff package. On a full-mode
connection, a sync also sets it on the servers registered or submitted in AI
Studio that lack it, up to 50 for each connection and sync; the others follow
at later syncs, and the run says how many are left. Servers that get their
token validation from the same sync are not held back by this limit, but they
count toward the 50, so fewer of the others follow in that sync. In the same
write it takes out `stripAuthorizationData`, with which Tyk refuses OAuth
2.1 calls. It changes nothing else in the definition.

An upstream that relies on the client's token needs a credential of its own: a
static header, or basic authentication in the definition's
`upstream.authentication`. After a sync has set the header, administrators get
a notification that names up to 20 servers and counts the others; the audit
trail records every one. Check what their upstreams need.

On OAuth 2.1 proxies, AI Studio refuses these request header settings, for all
calls or for a single operation, tool, resource or prompt, in the definition,
the overrides and the connection's API template:

- another `Connection` header, or its removal. Where Tyk exchanges the
  token on every call, any `Connection` header;
- an added `Authorization` header: Tyk would check it instead of the client's
  token. Use another name, such as `X-API-Key`;
- the removal of the `Authorization` header: Tyk needs the token until its last
  check;
- a copy of the client's token in another header
  (`$tyk_context.headers_Authorization`).

If a proxy without token validation has such a setting, the sync changes
nothing and its run says why.

A sync leaves a proxy as it is and notifies the administrators with the reason
if the proxy:

- takes the client's token from another place than the `Authorization` header;
- has `Connection` or `Authorization` request headers of its own;
- has a request header transform that is switched off but has entries;
- has another sign-in method in use, such as access keys;
- has the same field in two spellings. Remove one at Tyk.

Check what the upstream of these servers gets. A proxy that exchanges the token
on every call does not need the header. It is on the list only if something is
wrong with the [audiences it accepts](#accept-tokens-for-the-upstream-s-audience).

The notification comes once for each list of servers, not at every sync. If a
sync finds the list empty or changed and the same list comes back later, the
notification comes again. The other notifications about lists of MCP servers to
check work the same way.

To send the upstream the client's token as well, replace the header on the Tyk
Dashboard with another `Connection` header, such as `Connection: keep-alive`.
AI Studio then refuses pushes of this server's definition as long as that
header is there. Do this only for an upstream that may use the token in the
user's name. [Token exchange](#upstream-identity) is the better choice: it
gives the upstream a token of its own. If you only take the header out, the
next sync sets it again. A sync does not change proxies created on the
Dashboard, unless a submission adopted them.

Tyk refuses the OAuth 2.1 calls of a server with `stripAuthorizationData`. If
another sign-in method is in use there, AI Studio leaves the setting on,
because it may keep that method's credential from the upstream. Administrators
get the notification *OAuth 2.1 calls refused by Tyk*, unless the server is in
the list above for another reason. To have the calls accepted, remove the other
sign-in method. On a full-mode connection, the next sync then takes the setting
out. A push leaves the setting on in the same way and shows a warning.

**Connections that are not in full mode.** AI Studio does not change the proxies
there. The notification *MCP servers to check for client credentials* names the
servers registered or submitted in AI Studio to check, and the credential to
look for: the client's Tyk key, its OAuth 2.1 token, or both. Check what each
upstream gets, and whether it may have it. *OAuth 2.1 calls refused by Tyk* also
names the servers there. To have their calls accepted, change the server at Tyk
in this order:

1. Remove any other sign-in method in use.
2. Add the global request header `Connection: Authorization` if it is missing,
   unless Tyk [exchanges the token](#upstream-identity) on every call.
3. Take `stripAuthorizationData` out.

Or put the connection in full mode and remove the other sign-in method; the next
sync does the rest.

If a server there exchanges the token on every call but has the header
`Connection: Authorization`, the upstream does not get the exchanged token
either. Administrators get a notification; remove the header at Tyk.

OAuth 2.1 needs a Tyk Dashboard connection. A Tyk Gateway (open source)
connection has no policies for AI Studio to use, so the wizard does not offer
it there.

#### Sign in with Microsoft Entra ID

Entra ID puts the app ID into its tokens as the audience, and the short name of
a scope, such as `mcp.call`. At the sign-in it needs the full name,
`api://<app ID>/mcp.call`. So AI Studio and Tyk need a few settings of their own.
Like all OAuth 2.1 sign-in, this needs a Tyk Dashboard connection.

1. **In Entra ID**, use an app registration of its own for each MCP server.
   With a shared one, a token for one server can work at the other.
   - First set `requestedAccessTokenVersion` to `2`, under `api` in the app's
     manifest. With version 1 tokens, Entra ID can refuse the endpoint URL
     below.
   - Under **Expose an API**, add the scope, for example `mcp.call`.
   - Add the server's endpoint URL as a second Application ID URI
     (`identifierUris`), next to `api://<app ID>`. It must be exactly the URL
     that clients call. Entra ID accepts none that ends with a slash.
2. **In AI Studio**, register the server with these values:

   | Field | Value |
   |---|---|
   | Authorization servers | `https://login.microsoftonline.com/<tenant ID>/v2.0` |
   | Scopes | The short name: `mcp.call` |
   | Token audience | The app ID alone, without `api://` |

3. **In the Tyk Dashboard**, change two parts of the proxy's definition, so that
   clients are told the full name while Tyk checks the short one. Open the proxy
   under **AI Protocols > MCP**, choose **Actions > View MCP Proxy Definition**,
   and then **Save MCP Proxy**. Leave the rest as it is, `security` and
   `scopeCheck` too.

   ```yaml
   components:
     securitySchemes:
       oauth21:
         type: oauth2
         flows:
           authorizationCode:
             authorizationUrl: https://login.microsoftonline.com/<tenant ID>/oauth2/v2.0/authorize
             tokenUrl: https://login.microsoftonline.com/<tenant ID>/oauth2/v2.0/token
             scopes:
               api://<app ID>/mcp.call: Call the server
   x-tyk-api-gateway:
     server:
       authentication:
         securitySchemes:
           oauth21:
             protectedResourceMetadata:
               autoDeriveScopes: false
   ```

   This is only the part to change, not a whole definition. AI Studio refuses
   the change to `autoDeriveScopes`, so make it in the Dashboard. Later syncs
   and pushes keep it.
4. **For the MCP client**, register an app in Entra ID too, because Entra ID
   does not let MCP clients register themselves. Make it a public client with
   the client's redirect URI and the delegated permission for the server's
   scope, with consent. Then enter its client ID in the MCP client. A client in
   which you cannot enter one cannot sign in.

The server's OAuth metadata then lists only the full name under
`scopes_supported`. A user whose token lacks the scope gets a `403` that names
the short one. An MCP client may then start a new sign-in with it, and the user
sees an error from Entra ID (`AADSTS9010010`). Check in Entra ID that the
client's app has the permission for the scope, with consent for this user.

To exchange the token for the upstream, see [Token exchange with Microsoft Entra
ID](#token-exchange-with-microsoft-entra-id).

### Upstream identity

The upstream identity is how the gateway identifies itself, and its caller, to
the MCP server behind the proxy. The server's page shows which one is in use.

| Upstream identity | What the MCP server sees |
|---|---|
| None | No fixed header and no exchanged token. |
| Static header | One fixed credential, the same for every caller. |
| Token exchange | A token for the user (impersonation), or for the user and the agent (delegation). |

**Token exchange** swaps the caller's token at your identity provider and
sends the result upstream. It is for remote MCP servers with OAuth 2.1
consumer authentication, because the caller's token is what gets exchanged.
It replaces a static upstream header. The server also has to [accept tokens for
the upstream's audience](#accept-tokens-for-the-upstream-s-audience).

| Field | Meaning |
|---|---|
| Grant | **Token exchange (RFC 8693)**, or **JWT bearer delegation at the identity provider (RFC 7523)**, which sends the caller's token as the assertion. The second one is not Tyk's own upstream JWT bearer, where the gateway signs an assertion and no user is involved. |
| Token endpoint | Where the gateway exchanges the token. |
| Token issuers | The issuers whose tokens this provider exchanges. If you leave it empty when you register the server, AI Studio enters the issuers of the server's authorization servers. A push does not fill it in. |
| Client authentication | A client secret (basic or post), or **Private key JWT** with the ID of a certificate stored in Tyk. |
| Client id, Client secret | The gateway's own client at the identity provider. |
| Audience | The upstream's audience, which the exchanged token carries. No other MCP server may use it. The review step asks you to [accept it](#accept-tokens-for-the-upstream-s-audience). Administrators only. |
| Scopes, Timeout | Optional: what to ask for, and how long to wait, such as `15s`. |

**Delegation (Tyk 5.17)** also sends an *actor token* that names the agent. Use
it with the **Token exchange (RFC 8693)** grant only: Tyk does not support actor
tokens with the JWT bearer grant.

| Field | Meaning |
|---|---|
| Actor token source | The gateway fetches it with client credentials, the caller sends it in a header (default `X-Actor-Token`), or a fixed token. A fixed token is for testing only: every call is made as the same agent. |
| Actor token type | Access token, or JWT for identity providers that insist on it. |
| Require the user's token to allow this actor | The user's token must name the actor in `may_act`. |
| Remove it before the upstream, Reject calls without it | For a token the caller sends. Both are on by default. |

Secrets are write-only. They go to Tyk, and AI Studio neither stores nor shows
them. A reference such as `env://NAME`, `secrets://name`, `vault://path` or
`consul://path` is passed on for Tyk to resolve.

#### Accept tokens for the upstream's audience

Tyk checks the token more than once during a call, and after the exchange it
checks the exchanged token. Token exchange therefore works only if the server
accepts tokens for the upstream's audience next to its own. An administrator
has to accept these audiences by name, because this has two limits:

- **A client that has a token for the upstream can call the server.** It needs
  no token made for this server. Check at your identity provider who can get
  one.
- **Analytics do not name the calling agent, and its calls are not booked to an
  App.** Do not use token exchange where you need usage or cost for each App.

You accept them when you register the server, and when a push turns token
exchange on or adds an audience to it. If a server does not accept an audience
that its token exchange already asks for, accept it with a push in the same way.
AI Studio works out the list from the finished definition, with the connection's
API template and your overrides. A checkbox names the audiences:

- when you register a server, on the **Review and create** step. **Create** stays
  off until you tick it;
- in the **Definition** section of the server's page, after **Validate
  definition**. It names only the audiences that the server does not accept yet.
  Any edit or new validation clears it.

Only an administrator can accept them. The `mcp-servers: execute` permission is
not enough: for a custom role that has it, the checkbox is off.

In the API, a dry run of `POST /mcp-servers/register` or
`POST /mcp-servers/{id}/push` (`?dry_run=1`) returns the list as
`upstream_audiences`. For a push, these are only the audiences that the server
does not accept yet. Send exactly the names from the list as
`accepted_upstream_audiences`, at the top level of the request, next to its other
fields:

```json
{"accepted_upstream_audiences": ["https://crm.example.com"]}
```

- AI Studio refuses a registration without the names, and any request with names
  other than the ones on that list. It says which ones it needs. This
  also happens if an edit at Tyk or a changed template changed the list after the
  dry run.
- A push without the field accepts no new audience. It is refused if it turns
  token exchange on or changes its audiences so that the server has to accept
  another one. If the push itself turns token exchange off or changes its
  audience, the audience that is no longer needed is taken out, with or without
  the field.
- If the dry run returns no list, leave the field out.
- Anyone but an administrator who sends names gets a `403`, in a dry run too.

AI Studio refuses token exchange if a provider names no audience, also with the
JWT bearer grant, or if an audience is the server's own or its endpoint, is used
by another MCP server, or is a URL that is not valid or has a credential or a
fragment in it. In the same way, a new server cannot use an audience that another
server accepts for its upstream. AI Studio compares the servers it knows; check
at your identity provider that nothing else uses the audience.

On a server created on the Tyk Dashboard, AI Studio does not set the accepted
audiences. Add them to the allowed audiences of the server's JWT scheme there.

A submission cannot accept audiences. If the connection's API template turns
token exchange on, AI Studio refuses to validate the submission or to create its
proxy, whatever its sign-in method. Register the server on the **MCP servers**
page instead, or use a template without token exchange.

If the definition of a new server turns token exchange on but the server does not
use OAuth 2.1 sign-in, AI Studio does not check the audiences. The review step
then shows a warning that lists them.

The exchanged token also has to pass the server's other checks, or Tyk refuses
the calls:

- it must come from one of the server's own authorization servers;
- if the server requires scopes, it must carry them. Request them in **Scopes**
  too.

Tyk also refuses the client's token if no provider names its issuer. AI Studio
shows a warning with the issuers that are missing, when you register the server
and when you push. Add them to the issuers of a provider.

The server's page shows warnings under **Upstream identity**: which upstream
audiences the server accepts, which it does not accept, so that Tyk refuses the
calls, and whether Tyk exchanges the token of every call. The API returns them as
`upstream_warnings` in the server's details. If you add a second JWT scheme to
the server at Tyk, these warnings can be wrong or missing; check the accepted
audiences at Tyk then.

A sync does not change the accepted audiences. It notifies the administrators
about a server that:

- does not accept its upstream's audience: Tyk refuses its calls. Accept the
  audience in the **Definition** section of the server's page;
- shares the audience with another MCP server: a token for one can work at the
  other. Give each an audience of its own;
- has a token exchange provider with the JWT bearer grant and no audience, so AI
  Studio cannot tell whether the server accepts the exchanged token. Set the
  provider's audience to the one your identity provider issues;
- still accepts the audience after token exchange was turned off, or its
  audience changed, on the Tyk Dashboard. Remove the audience from the allowed
  audiences of the server's JWT scheme there. A later push does not remove it,
  because AI Studio cannot tell why it is on the list.

**Calls without an exchange.** Tyk does not exchange the token of every call if
a provider with the RFC 8693 grant has no default audience, if a path or tool
needs no sign-in, or if the definition has another OAuth 2.1 scheme without
token exchange, even one that is switched off. AI Studio then keeps the header
`Connection: Authorization` on the proxy. Neither the client's token nor an
exchanged one reaches the upstream, and administrators get a notification. Set
the default audience of each provider (**Audience** in the registration form),
require the sign-in everywhere and remove the other scheme, or turn token
exchange off. Remove the scheme at Tyk: AI Studio refuses a push that adds or
removes one. Once every call is exchanged, the next push or full-mode sync takes
the header out.

#### Token exchange with Microsoft Entra ID

Entra ID exchanges tokens with its on-behalf-of flow, which is the JWT bearer
grant with one more parameter.

1. **In Entra ID**, give the MCP server's app a client secret and the delegated
   permission for the upstream's API, with consent. Set
   `requestedAccessTokenVersion` to `2` for the upstream's app too.
2. **In AI Studio**, register the server with token exchange:

   | Field | Value |
   |---|---|
   | Grant | **JWT bearer delegation at the identity provider (RFC 7523)** |
   | Token endpoint | `https://login.microsoftonline.com/<tenant ID>/oauth2/v2.0/token` |
   | Client authentication | **Client secret (post)** |
   | Client id, Client secret | Those of the MCP server's app |
   | Audience | The app ID of the upstream's API alone. With `api://`, Tyk refuses the exchanged token. |
   | Scopes | Required: `api://<upstream app ID>/<scope>`. The token still carries all the scopes of that API that have consent. To limit it, limit the consent. |

3. **Then push one more setting.** If you changed the proxy in the Tyk
   Dashboard, sync the connection first. Otherwise AI Studio refuses the push.
   In the **Definition** section of the server's
   page, add this to the entry in `tokenExchange.providers`, next to
   `grantType`, and push it to the Dashboard:

   ```json
   "customParams": {"requested_token_use": "on_behalf_of"}
   ```

   Without it, Entra ID refuses the exchange (`AADSTS900144`) and the client gets
   a `502`. After a sync, AI Studio shows the value as `***`. A later push keeps
   the real one.

If the MCP server requires a scope, the exchanged token must carry a scope with
the same short name, so the upstream's API has to offer one.

### Tool names and descriptions

On a connection with **Remote tool overrides**, you can expose a remote
server's tool under another name or description. Each upstream tool can have
one override, and the exposed names must differ.

### Advanced overrides

**Advanced: x-tyk-api-gateway overrides** takes a JSON merge-patch (RFC 7396)
for Tyk settings the wizard does not offer. `null` removes a key:

```json
{"middleware": {"global": {"contextVariables": {"enabled": true}}}}
```

Overrides cannot change what the wizard sets: the proxy's identity and kind,
the listen path, consumer authentication, `stripAuthorizationData`, the
upstream identity, gateway tags, or where requests go. Under `upstream` only `rateLimit`,
`certificatePinning`, `mutualTLS`, `tlsTransport`, `preserveHostHeader` and
`preserveTrailingSlash` are accepted.

AI Studio checks the overrides itself first. A Dashboard then validates them
when the proxy is created; if it refuses, AI Studio shows its message and
saves nothing. A Tyk Gateway connection validates them in the preview.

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
as it masks `upstream.authentication`, the value of every header added by
a request-header transform (global or per operation), and secret settings
under `server.authentication` (a JWT `source`, OAuth notification shared
secrets, introspection and token exchange client secrets, a token endpoint
URL that contains a credential, and every value in a token exchange
provider's `customParams`, whatever its name; the names are shown). Put
credentials only in the fields made for them, such as **Client secret**, and
never in `customParams`. Header values are
masked whatever the header is called, so a harmless one such as `X-Region`
shows `***` too. The one exception is `Connection: Authorization`, which AI
Studio itself adds to OAuth 2.1 proxies. The protected resource and the ID
extractor's `source`, which says where Tyk finds the ID, are shown.

The server page's editor works on that masked copy. When you push a
definition:

- only what you changed is written, on top of the live document, so fields
  that AI Studio does not know are kept;
- every masked value you left alone keeps its live value. In a list, such as
  the token exchange providers, a value belongs to the entry with the same
  name and endpoints, so you can remove, add or reorder entries. An entry
  without a name is matched by its endpoints and client ID. If two entries
  match, AI Studio refuses the push until you enter the real values. If you rename
  an entry or change one of its endpoints, enter its secrets again; AI Studio
  refuses the push otherwise;
- the push is refused if the proxy changed on the Dashboard since you loaded
  it;
- a proxy created on the Dashboard needs an explicit confirmation.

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

A call counts for an App, and so for an [agent](./agent-identity.md#agents),
only when the record proves who called. AI Studio looks at, in this order:

1. **The key.** It is one AI Studio minted for the App on this connection,
   matched by the key hash the Gateway records, or by the key itself on a
   Gateway with `hash_keys` off.
2. **The token's client**, for calls with a token from your identity provider.
   The OAuth client is [bound to an App](./token-authentication.md), and all of
   this is true:
   - the server uses OAuth 2.1, validates tokens of exactly one issuer and
     accepts no other credential;
   - the binding is approved, no other App has an approved or pending binding
     for the same client ID and issuer, and no other tenant has a rejected
     one;
   - the App already has the MCP server in AI Studio, or had access to it at
     the time of the call. In practice, the server was added to the App while
     it still accepted keys: a server that accepts tokens only
     [cannot be attached to an App](#servers-without-keys).
3. **The key alias**, for calls without an OAuth client. It names an App that
   holds or has held a key on this connection, and the server accepts access
   keys only.

Every other call is counted for its server only. That includes:

- calls to servers that accept more than one kind of credential, when the key
  is not one of AI Studio's;
- calls with a token to a server that the App doesn't have in AI Studio;
- calls with a token to a server that uses plain JWT instead of OAuth 2.1;
- calls with a token to a server that sends an actor token upstream: the agent
  is then the actor, which Tyk does not write to its analytics;
- calls to a server with token exchange, because the record does not name the
  calling agent. See [the limits](#accept-tokens-for-the-upstream-s-audience);
- calls with a token through an aggregator;
- calls to servers with client certificates or without authentication.

A call through an aggregator can be matched by key alias only when it is an
App's own aggregator, made by AI Studio.

AI Studio stores no API keys, request or response bodies or client addresses.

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
- Calls that an App's [aggregator](#one-endpoint-for-an-app-s-servers) itself
  refuses, such as a call to a tool it does not offer, are not in the
  statistics. The aggregator's own records, also those of calls that succeed,
  are counted as calls to an unknown API.
- REST-to-MCP proxies report no upstream latency; use the total.
- Calls that arrive after their server was deleted are counted as unknown
  APIs and dropped.

## Permissions

| Resource | Group | Actions | Notes |
|---|---|---|---|
| `tyk-connections` | Settings | read, write, delete, execute | execute: activate, disable, probe, sync now. Sensitive and privileged. |
| `mcp-servers` | Context management | read, write, delete, execute, publish | write: presentation, catalogs, bundle; publish: portal visibility; execute: register, discover an upstream's tools, push, prepare for aggregators, link, create policies, download a handoff with the credential. Not included, administrators only: [accepting the upstream's audiences](#accept-tokens-for-the-upstream-s-audience) and choosing the access policy for OAuth 2.1 tokens. |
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
Dashboards. The same goes for the authorization servers of an
[OAuth 2.1](#oauth-2-1-consumer-authentication) proxy.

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
- One bundle per server. Apps cannot choose between several plans of a server
  yet.
- The minimal policy creator writes plain access rights. Tyk's per-primitive
  policy fields for MCP are documented, but a Dashboard 5.14 rejects or drops
  them, so primitive-level rules are made on the Dashboard.
- Key rotation has no grace window: the old key stops when the new one is
  shown. If the Dashboard refuses the revoke, the old key keeps working
  until a sync revokes it (see [Minting](#minting)).
