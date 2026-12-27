# Tyk APIM ↔ AI Studio MCP integration — discovery & design spec

Status: design 2026-09-16; implemented M1–M7 (see §18) and verified live against Tyk Dashboard 5.14 + Gateway EE on 2026-09-16 (§19). Reviewed once for codebase and Tyk API consistency. Enterprise Edition only. Target: AI Studio ≥ 2.2, Tyk Dashboard/Gateway ≥ 5.13 (remote MCP proxies), ≥ 5.15 for REST-to-MCP.

Open-source Tyk Gateways without a Dashboard are a second connection kind (`kind: gateway`), specified in `features/TykOSSGatewayMCP.md`.

## 1. Context

Tyk Gateway now natively terminates MCP (Streamable HTTP, JSON-RPC 2.0, spec 2025-11-25) as **MCP proxies**: Tyk OAS definitions with `mcpTools` / `mcpResources` / `mcpPrompts` middleware, per-primitive policies, OAuth 2.1 protected-resource metadata, and MCP analytics. That is the supported way for a Tyk customer to run MCP in production.

AI Studio's own MCP surfaces are the wrong tool for that job:

- The embedded gateway serves MCP only as a shim *over Studio Tools* (`proxy/proxy.go` `handleMCPTool*`); it never consumes remote MCP servers. Since 2026-09-18 that shim is a per-tool **access method**, off for new tools (`features/Tools.md` section 5a), and the product uses one vocabulary to keep the two apart: a *Tool* is served by AI Studio and may have an MCP endpoint; an *MCP server* (this spec) is served by a Tyk Gateway. User-facing text never calls a tool's endpoint an "MCP server", calls a server's primitives "MCP tools", and the portal labels each endpoint `Served by AI Studio` or `Served by Tyk Gateway`. A tool catalog page lists the MCP servers published in it.
- The internal `mcp-registry` plugin (`tyk-internal/plugins/mcp-registry`, KV-backed, proxies through the microgateway) exists for Tyk Technologies' own use only; it is not a customer feature and is not part of this integration.
- Yet the platform was designed for an "MCP servers" asset class: `mcp_servers` is the canonical example in `docs/site/docs/plugins-resource-types.md`, `docs/site/docs/architecture.md:18` already promises portal users can browse MCP servers, and nothing implements it.

The gap: AI Studio Enterprise is the governance, discovery and consumption layer for AI in the org, while the APIM stack owns the MCP data plane. This spec makes the two work as one system for four capabilities:

1. **Discovery** (Dashboard → Studio): MCP proxies are imported and published to the AI Portal as a first-class asset class.
2. **Registration** (Studio admin → Dashboard): an admin creates an MCP asset in Studio and pushes it to the Dashboard as a managed proxy.
3. **Community registration** (Portal user → admin approval → Dashboard): the same, initiated by a portal user through the existing submission workflow.
4. **Access credential brokering**: Studio mints, tracks, updates and revokes Tyk keys for Apps that use MCP assets, records who has access to what, and handles the auth modes a Tyk MCP proxy can enforce (including the OAuth ones where Studio mints nothing).

### Decisions already taken (with the user)

| Decision | Choice | Why |
|---|---|---|
| Packaging | **In-tree enterprise feature** (`services/tykmcp` contract + `enterprise/features/tykmcp` + core `models/`), not a marketplace plugin | Plugins are KV-only, cannot reach the secrets store, cannot page/filter in SQL, and their mutations audit as one opaque RPC record. Connection credentials, reviewer workflow, minted-key ledger and a leased sync worker are relational, audited state. Follows the webhooks pattern. |
| Data plane | **Tyk Gateway only.** Studio never proxies MCP traffic for Tyk-managed servers. Clients call the Tyk listen path with a Tyk-issued key. | Removes the double enforcement surface; the Tyk-internal plugin stays out of the customer product. |
| Chat / agents consuming Tyk MCP servers | **Design-only later phase** (§13) | Studio has no MCP client today; sizeable, separable. |
| Credential model | **Studio-minted Tyk keys per App per connection**, built from **policy bundles pinned per MCP asset**, never one policy per app | Tyk policies are templates: editing a pinned policy's limits changes every linked key at request time, no Studio work. Mirrors the Tyk Developer Portal (Products = ACL policies, Plans = rate/quota policies, merged into one key). |
| Connection trust levels | **Three modes**: `catalogue`, `broker`, `full` | Low-trust orgs (platform team owns APIM, AI team read-only), mid-trust (AI team may mint keys against pinned policies), same-team (AI team may create proxies and policies). Studio runs at the lower of the declared mode and what it can verify. |
| Consumption tiers | **One bundle per asset in v1**; tier picker is a follow-on (§14) | Keeps the App builder unchanged. |
| Key drift | **Automatic, audited; approval only when access widens** | Removals apply immediately; a policy that grants a *new* proxy re-enters approval unless the actor holds `mcp-credentials:execute`. |
| License gate | Enterprise availability only (`tykmcp.IsEnterpriseAvailable()`); **no new license claim** | Licensing has no capacity for new claims. If a claim is ever added it must follow the restrict-only form at `services/service.go:437-438` (`!ok \|\| ent.Bool()`), not the `handleFeatureSet` absent-means-false form. No config switch may relax the gate. |

### Non-goals (v1)

- Proxying MCP through the Studio microgateway or embedded gateway for Tyk-managed servers.
- Replacing Tyk's MCP Designer: Studio's registration forms cover the common shapes; anything exotic is edited in the Dashboard and synced back.
- Cataloguing MCP servers that are not behind Tyk (kept possible by a nullable connection id, not built).
- Tyk Developer Portal interplay beyond "another outlet".
- Tyk Classic API definitions: MCP proxies are Tyk OAS only.
- Deferred to §14 after review: discovery probe key, rotation grace window, CSV export of the access report.

## 2. Glossary

| Tyk term | Meaning | Studio term |
|---|---|---|
| MCP proxy / MCP OAS definition | Tyk OAS doc with `x-tyk-api-gateway` and MCP middleware, listed at `GET /api/mcps` (excluded from `/api/apis`) | **MCP server** (asset) |
| Remote MCP server | `upstream.url` is a remote MCP endpoint | kind `remote` |
| REST API to MCP (5.15+, Enterprise) | `upstream.url = tyk://<api-id>/mcp` + root `x-tyk-mcp-server.primitives[]` | kind `rest_to_mcp` |
| Primitives | tools / resources / prompts; each may carry `ignoreAuthentication`, `security`, `scopeCheck` | tools, resources, prompts (with per-primitive auth) |
| Security policy, partitions `acl`, `rate_limit`, `quota`, `complexity`, `per_api` | Template applied to many keys. MCP-only ACL fields (`mcp_access_rights`, `json_rpc_methods_access_rights`, `mcp_primitives`, `json_rpc_methods`) are **documented but absent from the nightly swagger and the 5.14 schema**; treated as unverified until M4 | **policy** (cached), **bundle** (pinned set: one access policy + 0..n consumption policies) |
| Key / session (`SessionState`, `apply_policies`, `alias`, `meta_data`, `expires` epoch, `key_hash`) | Consumer credential | **MCP credential** (minted key ledger row) |
| Dashboard user access key (`Authorization` header) | Per-user Dashboard API key | **connection token** |
| PRM (RFC 9728) | `securitySchemes[<name>].oauth2.protectedResourceMetadata` (wins), `securitySchemes[<name>].protectedResourceMetadata` (what AI Studio writes), or the deprecated `authentication.protectedResourceMetadata` | surfaced on the asset detail page |

## 3. Architecture

```
 AI Studio (control plane, Enterprise)                       Tyk APIM
 ┌──────────────────────────────────────────────┐            ┌─────────────────────────┐
 │ Admin UI      Portal UI      Submission flow │            │ Tyk Dashboard :3000     │
 │   │              │               │           │  REST      │  /api/mcps              │
 │   ▼              ▼               ▼           │ (user key) │  /api/portal/policies   │
 │ api/tykmcp_handlers.go  api/portal_catalog…  │◀──────────▶│  /api/keys[/…]          │
 │   │                                          │            │  /api/apis (REST→MCP)   │
 │   ▼                                          │            └────────────┬────────────┘
 │ services/tykmcp (contract, CE stub)          │                         │ config push
 │ enterprise/features/tykmcp                   │            ┌────────────▼────────────┐
 │   client/   dashboard client + URL policy    │            │ Tyk Gateway(s) :8080    │
 │   sync/     leased poll: proxies, policies   │            │  /<listen-path>/mcp     │
 │   broker/   mint / drift / revoke keys       │  MCP over  │  auth, ACL, rate, quota │
 │   register/ create/update proxies, policies  │  HTTP      │  MCP analytics          │
 │ models/tyk_connection.go, mcp_server.go, …   │   ▲        └────────────┬────────────┘
 └──────────────────────────────────────────────┘   │                     │
                                                    │                     ▼
        MCP clients (Claude Desktop, IDEs, agents) ──┘            upstream MCP servers / REST APIs
        hold a Studio-minted Tyk key (or an OAuth token from the advertised AS)
```

Studio is the catalogue, the approval workflow, the credential broker and the audit ledger. Tyk enforces. Nothing on the MCP data path touches Studio.

Layering follows `features/Webhooks.md`: core owns the models (migrated in both editions), the service contract, the CE stub, the HTTP handlers and the UI; the enterprise submodule owns the implementation, registered by `enterprise/features/tykmcp/init.go` and one blank import in `main_enterprise.go`. **Every write handler goes through the enterprise service**, so in CE and in a disabled ENT state (`Status().Enabled == false`) no write path exists: `GET /api/v1/tyk-mcp/status` answers 200 `{available:false}`, every other route 403 `ErrEnterpriseFeature` (exactly the webhooks convention, `api/webhook_handlers.go:221-223`).

## 4. Trust model: connections and modes

A **Tyk connection** is one Dashboard URL + one Dashboard user access key + one organisation. Several connections are supported; every MCP asset, policy and credential belongs to exactly one.

| Mode | Studio may | Dashboard user needs | Typical org |
|---|---|---|---|
| `catalogue` | list/import MCP proxies, list policies, list Tyk OAS APIs (for REST-to-MCP source pickers), read details of keys it minted earlier (reconciliation after a downgrade) | apis read, policies read, mcp read (+ keys read if downgraded from broker) | platform team owns APIM; AI team discovers and publishes; registrations become **handoff packages** (§7.3) |
| `broker` | catalogue + mint/update/revoke keys against pinned policies | + keys write | AI team runs the AI portal on top of platform-managed proxies |
| `full` | broker + create/update MCP proxies, create policies (minimal creator), delete studio-origin proxies | + apis write, policies write, mcp write | same team, or high trust |

**Declared vs effective.** The admin picks the declared mode. On save, on activation and on every sync Studio runs a **capability probe** with side-effect-free calls. Because the Dashboard offers no permission-introspection endpoint usable with an API key (`/api/users/me` is cookie-only and 404s with a key on 5.14), write capabilities can only be proven by a real write:

| Capability | Probe | Result states |
|---|---|---|
| `mcp_read` | `GET /api/mcps?p=0` | ok / denied |
| `policies_read` | `GET /api/portal/policies?p=1` | ok / denied |
| `apis_read` | `GET /api/apis?p=1` | ok / denied |
| `mcp_supported`, `rest_to_mcp_supported` | `GET /api/schemas/apidefs/mcp` exists; schema mentions `x-tyk-mcp-server` | ok / no |
| `keys_write` | `POST /api/keys/preview` with a synthetic session (validates without creating; proves the endpoint exists, not write rights) | `unverified` until the first successful mint, then ok; denied on 403 |
| `keys_read_by_hash` | lazily, on first reconcile | unverified / ok / denied |
| `mcp_write` | `POST /api/mcps?dryRun=true` (schema validation only) | `unverified` until first successful create |
| `mdcb_read` (only when MDCB is configured) | `GET {mdcb_url}/dataplanes` | ok / denied / unreachable; never blocks the connection |
| `policies_write` | none exists | `unverified` until first successful create |
| `key_update_by_hash`, `key_delete_by_hash` | a throwaway key that is changed and deleted by its hash (§7.4) | ok / denied; `unverified` without an MCP proxy to make the key for. A revoke also updates the second |

The effective mode is the lower of the declared mode and the probed capabilities; `unverified` capabilities let the mode stand but are shown as such in the UI, and the first 401/403 on a real call flips the connection to `degraded` with the failing capability named, notifies admins (`NotificationService.NotifyDirect`), and the Studio action returns `ErrCapabilityUnavailable` (typed, not a 500).

**Host-managed connection** (added 2026-10-02): an embedding host that is a Tyk Dashboard passes `studio.Options.HostTykConnection`; Studio keeps one connection for it under `host_key = "host"`, activates it itself after the normal probe, keeps the host's URL, org, mode and gateway URL read-only (`ErrHostManaged`), and asks the host's `Token` func for the key on every request instead of storing one. See `features/Embedding.md` ("The host's Tyk Dashboard connection").

**Connection lifecycle**: `pending → active → disabled`, plus `degraded` as an overlay flag. Creating or editing URL/token/mode needs `tyk-connections:write`; activating needs `tyk-connections:execute` (the outward-data precedent from webhooks approve). `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR` (default `true` since 2.4, TAS-95) enforces four-eyes like `WEBHOOKS_REQUIRE_DIFFERENT_APPROVER` (`tykmcp.ErrSameActivator`, a 403 naming the variable; the dev and UI test stacks set it to `false`).

### 4a. Gateway segmentation and MDCB (optional per connection)

In sharded deployments (MDCB data planes, or Dashboard-connected gateways started with `node_is_segmented` and tags) a definition is loaded only by gateways whose tags match `x-tyk-api-gateway.server.gatewayTags`. A proxy created from Studio without tags would be loaded by every non-segmented gateway and by no segmented one, which is an operational trap for a submitter who cannot know the topology. Two sources tell Studio which tags exist:

- **MDCB**: when `mdcb_url` + `mdcb_access_token` are set, the probe and every sync call `GET {mdcb_url}/dataplanes` (`X-Tyk-Authorization`), extract `group_id`, `tags`, `node_id`, `node_version`, health and host details into `data_planes`, and discard the rest. The raw body is never logged or stored: each node object carries the gateway's own `api_key`. Failures degrade only the MDCB capability (`mdcb_read`), never the connection.
- **Manual**: `known_gateway_tags` for segmented-but-not-MDCB stacks, or to label tags MDCB reports (`{tag, label, description}`).

The **deployment target** control (registration wizard, submission form, edit form, handoff package) is rendered only when the union of discovered and known tags is non-empty. It is a multi-select of tags showing, per tag, the data planes that carry it and their node count and health; the choice writes `gatewayTags {enabled:true, tags:[…]}`. A connection whose data planes are all untagged and whose known list is empty shows nothing, and the definition is created without `gatewayTags` (today's behaviour). When tags exist but the user picks none, the form warns that only non-segmented gateways will load the proxy and requires an explicit confirmation. The admin review of an imported proxy shows its tags and flags a mismatch against the discovered set (a tag no data plane advertises) as a warning.

**Dashboard-side identity.** Recommended: a dedicated Dashboard user per Studio connection whose Dashboard permissions *are* the trust boundary; Studio's mode can only narrow it. Studio never uses the admin secret (the `admin-auth` header is never sent). The org id is admin-entered (pre-filled from `data.org_id` of the `keys/preview` response when available; an empty Dashboard has no listed object to read it from) and every synced object's `org_id` is checked against it.

## 5. Data model (core `models/`, AutoMigrate in both editions)

All new tables use `gorm.Model` unless noted; timestamps in UTC; JSON columns as `text` so the audit trail can snapshot rows.

**Secret column naming rule.** The audit diff redacts by column-name fragment (`enterprise/features/audit/diff.go:66-69`: `password, secret, api_key, apikey, token, auth_key, …, access_key, authorization, cookie`). Every encrypted column below therefore contains `token` or `secret` in its name, and a unit test asserts each is redacted in a snapshot diff.

**Encryption rule.** `secrets.EncryptValue` passes plaintext through when `TYK_AI_SECRET_KEY` is unset (`secrets/encrypt_fallback_test.go`). The GORM `BeforeSave` hooks on these models therefore **return an error** when `!secrets.EncryptionKeyConfigured()` instead of falling back, and the enterprise service reports `Enabled=false` in that state (webhooks precedent, `enterprise/features/webhooks/service.go:129-136`), so no write path exists without a key.

### `tyk_connections`
| Column | Notes |
|---|---|
| `name`, `description` | |
| `dashboard_url` | validated by the always-on URL policy (§10) |
| `gateway_base_url` | public base URL clients use to reach proxies (e.g. `https://gw.example.com`); the Dashboard API does not expose the gateway hostname. Used to render endpoint docs. |
| `dashboard_access_token` (`json:"-"`) | Dashboard user access key, encrypted by hooks. DTO carries `has_token` + last-4 hint. |
| `org_id` | admin-entered / pre-filled (see §4) |
| `declared_mode`, `effective_mode` | `catalogue \| broker \| full` |
| `capabilities` (text JSON) | per-capability `ok \| denied \| unverified \| no` + probe time; `dashboard_version` if detectable |
| `status` | `pending \| active \| disabled`; `degraded bool`, `degraded_reason` |
| `sync_interval_seconds` | default 300; min `TYK_MCP_SYNC_MIN_INTERVAL` |
| `next_sync_at`, `sync_lease_owner`, `sync_lease_until` | lease columns (§7.1) |
| `auto_publish` | default false; when true requires `default_privacy_score` and publishes as `SYSTEM` (audited) |
| `default_privacy_score` (nullable) | administrator-chosen; required for `auto_publish`. Without `auto_publish` every imported server keeps a null score until an administrator sets one, and publish refuses meanwhile |
| `accept_handoffs` | default true; lets `catalogue`/`broker` connections receive community registrations as handoff packages |
| `template_id` | optional Dashboard API template asset id (kind `oas-template`). Fetched with `GET /api/assets/{id}` and merged into every proxy Studio creates or pushes on the connection (template as base, the definition wins, arrays replaced, template identity dropped), mirroring what the Dashboard does for `POST /api/apis/oas?templateID=`; Dashboard 5.14 ignores `templateID` on `/api/mcps`, so Studio merges itself. Probe capability `template_read`; a template that cannot be fetched fails registration closed. Added 2026-09-17. |
| `key_defaults` (text JSON) | `expires_in_seconds` (0 = never), `alias_prefix`, `detailed_recording` |
| `allow_internal_host` | per-connection exemption for an internal Dashboard hostname (§10) |
| `mdcb_url` (nullable), `mdcb_access_token` (`json:"-"`, encrypted), `mdcb_allow_internal_host` | optional MDCB section (§4a); same URL policy and encryption rules as the Dashboard fields |
| `known_gateway_tags` (text JSON) | admin-maintained list of segmentation tags for Dashboard-connected segmented gateways without MDCB; merged with MDCB-discovered tags |
| `gateway_base_urls` (text JSON) | `{ "<tag>": "https://…" }` public base URL per deployment tag; `gateway_base_url` stays the default |
| `data_planes` (text JSON) | MDCB snapshot: `[{group_id, tags[], node_count, node_versions[], healthy, last_seen}]`; never the raw response (it carries each node's `api_key`) |
| `last_sync_at`, `last_sync_status`, `last_sync_error`, `last_probe_at`, `last_mdcb_probe_at` | |
| `created_by_user_id`, `activated_by_user_id`, `activated_at`, `lock_version` | |
| `host_key` (nullable, unique, `json:"-"`) | set on the connection an embedding host provides (`"host"`); the DTO carries `host_managed`. Its token column stays empty: the key comes from the host on each use |

### `mcp_servers` (the asset)
| Column | Notes |
|---|---|
| `connection_id` (FK, nullable for a future non-Tyk kind) | |
| `tyk_api_id` (unique with connection; nullable while `pending_platform`) | `x-tyk-api-gateway.info.id` |
| `name`, `name_overridden`, `slug` (unique), `description`, `long_description`, `logo_url`, `tags` (text JSON) | Studio-owned presentation; seeded from the definition on import; `name` follows the Dashboard unless overridden |
| `kind` | `remote \| rest_to_mcp` |
| `listen_path`, `transport_path` | `server.listenPath.value`; transport path taken from the OAS `paths` entry whose POST operation is the MCP transport (`mcpTransportPost`, else the first POST), default `/mcp` |
| `gateway_tags` (text JSON) | `{enabled, tags[]}` from `x-tyk-api-gateway.server.gatewayTags`; definition-derived, follows the Dashboard. Shown on the admin detail page always, and on the portal detail page as "Deployed to" (tag chips) |
| `endpoint_url`, `endpoint_urls` (text JSON) | default: `gateway_base_url + listen_path + transport_path` (respecting `strip`); when `gateway_tags.enabled`, one URL per tag that has an entry in the connection's `gateway_base_urls`, else the default with a "confirm the gateway host with your platform team" note. Recomputed when the connection's URLs change |
| `upstream_url` | admin-only, never in portal responses |
| `source_api_id` | REST-to-MCP only |
| `auth_mode` | proxy-level default derived from **the scheme objects**, not their names: OAS `components.securitySchemes[name].type/scheme/in` when present, else the vendor block's discriminator (`X-Tyk-Token`, `X-Tyk-JWT`, `X-Tyk-Basic`, `X-Tyk-OAuth`, `X-Tyk-ExternalOAuth`, `X-Tyk-OAuth2`, `certificateAuth`, `hmac`, `oidc`, `custom`). Values: `keyless \| auth_token \| basic \| jwt \| oauth_tyk \| oauth_external \| oauth21 \| mtls \| hmac \| custom \| mixed`; unresolvable ⇒ `custom` (not brokerable) |
| `auth_details` (text JSON) | header/param name and location for token schemes; PRM (`resource`, `authorizationServers[]`, `scopesSupported[]`, `autoDeriveScopes`, `wellKnownPath`) read from the scheme-level block first, deprecated top-level block second; never secrets |
| `primitives` (text JSON) | tools/resources/prompts known to Studio from `x-tyk-mcp-server` (REST-to-MCP) and the `mcpTools`/`mcpResources`/`mcpPrompts` map keys. Each: `type, name, description, annotations, auth {ignore_authentication, scopes}` |
| `definition` (text) | last synced OAS JSON with `upstream.authentication` values masked (`***`) |
| `definition_hash` | SHA-256 of the canonicalised **unmasked** doc (so a Dashboard-side upstream header change is still detected); the hash is computed before masking and the unmasked doc is discarded |
| `dashboard_state` | `active \| inactive \| missing \| pending_platform` |
| `origin` | `dashboard \| studio \| submission` |
| `submission_id` (nullable FK) | |
| `privacy_score` (nullable) | must be set before publish |
| `is_active` | published in the portal; `publish` refuses unless `dashboard_state=active` and `privacy_score` is set |
| `brokerable` | computed: `effective_mode ≥ broker` AND `auth_mode ∈ {auth_token, basic}` (or `mixed` including one of them) AND the bundle has a valid access pin |
| `owner_user_id`, `community_submitted` | |
| `last_seen_at`, `last_synced_at`, `lock_version` | |

Studio-owned fields (`description`, `long_description`, `logo_url`, `tags`, `name` when overridden, `privacy_score`, `is_active`, catalogue membership, bundle) are never overwritten by sync. Definition-derived fields always follow the Dashboard.

The GORM relation on `models.App` is `MCPServers []MCPServer gorm:"many2many:app_mcp_servers" json:"-"`, excluded from the generic `App.Get` preload; App DTOs carry a slim `mcp_servers[] {id, name, slug, connection_id, auth_mode, endpoint_url}` projection.

### `tool_catalogue_mcp_servers`
`tool_catalogue_id`, `mcp_server_id` — GORM many-to-many between `tool_catalogues` and `mcp_servers`. Portal visibility follows the platform's rule for tools: a server is visible to the teams granted the catalogues it belongs to (`AccessibleMCPServerQuery` joins `tool_catalogue_mcp_servers → tool_catalogues → group_toolcatalogues → user_groups`). A newly published server is in no catalogue until an administrator adds it, except under `auto_publish` (the Default tool catalogue). Replaced the direct team grants (`mcp_server_groups`) on 2026-09-17 after the UX review: visibility is a catalogue concern everywhere else in the product.

### `tyk_policies` (cache)
| Column | Notes |
|---|---|
| `connection_id`, `tyk_policy_id` (unique together) | |
| `name`, `active`, `is_inactive`, `partitions` (text JSON), `tags` (text JSON), `key_expires_in` | |
| `mcp_api_ids` (text JSON) | MCP proxy ids found in `access_rights`; non-empty ⇒ MCP-related |
| `is_partitioned`, `has_acl`, `has_rate_limit`, `has_quota`, `has_complexity`, `has_per_api` | denormalised |
| `studio_managed` | created by the minimal creator (tagged `studio-managed`, `meta_data.studio_connection_id`) |
| `raw` (text) | full policy JSON, admin-only |
| `dashboard_state` | `present \| missing` |
| `last_seen_at` | |

### `mcp_server_policy_pins` (the bundle)
`mcp_server_id`, `tyk_policy_id` (FK), `role` (`access \| consumption`), `position`, `invalid_reason` (set by sync when the policy vanishes or no longer covers the server). Rules in §8.2.

### `app_mcp_servers`
`app_id`, `mcp_server_id` (unique together).

### `mcp_credentials` (minted-key ledger)
| Column | Notes |
|---|---|
| `id` (UUID string PK) | |
| `app_id`, `connection_id`, `purpose` | partial unique index where `status` is not `revoked`, `failed` or `rotating_out`: one live key per App and connection, apart from the old key during a rotation. `purpose` is always `app`; `chat` is reserved |
| `status` | `minting \| active \| suspended \| rotating_out \| revoked \| failed` |
| `tyk_key_hash` | stable identifier; plaintext never stored |
| `tyk_key_plain_token` (`json:"-"`, encrypted) | only when the Dashboard runs unhashed keys (`key_id` equals the plaintext); needed for update/delete |
| `alias` | `<alias_prefix>app:<app_id>` |
| `applied_policy_ids` (text JSON) | what Studio last wrote/observed in `apply_policies`, Studio-owned ids only |
| `external_policy_ids` (text JSON) | ids present on the key that no pinned bundle owns; preserved, reported, never removed by Studio |
| `desired_policy_ids` (text JSON) | union of bundles of the App's servers on this connection |
| `plans_fingerprint` (nullable, schema 95) | hash of the servers on the key and the contents of their plans at the last confirmed write; no key, no plan contents. Empty: never checked, which is not "changed" |
| `drift` | `none \| pending_widen \| applying \| error` |
| `expires_at` | read back from the mint response `data.expires` (policies' `key_expires_in` override the request) |
| `minted_by_user_id`, `minted_at`, `revealed_to_user_id`, `revealed_at` | reveal happens exactly once, in the mint response |
| `revoked_by_user_id`, `revoked_at`, `revoke_reason`, `revoke_mode` (`deleted \| inactive_only \| switched_off \| requested`, §7.4) | |
| `last_synced_at`, `last_error`, `lock_version` | |

### `mcp_access_grants`
Who has access to what, independent of whether a key exists. One row per (`app_id`, `mcp_server_id`) with `user_id` (App owner at grant time), `grant_kind` (`key \| oauth \| keyless \| external`), `credential_id` (nullable), `granted_at`, `granted_by_user_id`, `revoked_at`, `revoke_reason`. Written on App credential activation **and on every binding change while the credential is active** (`UpdateApp` / `UpdateAppWithResources` paths in `services/app.go`, not only `ActivateAppCredential`). This satisfies "logged who has access" for OAuth/mTLS/keyless servers.

### `mcp_sync_runs`
`connection_id`, `started_at`, `finished_at`, `node_id`, `status`, counters, `error`. Retention `TYK_MCP_SYNC_RUN_RETENTION` (default 30 days).

### `submissions` (existing)
New `resource_type = "mcp_server"`. Concrete edits: `CreateSubmission` type check (`services/submission_service.go:106-107`), `createResourceFromSubmissionTx` dispatch (`:561-566`), `payloadCredentialFields` (`models/submission.go:83`) gains `upstream_auth_token`, and the `[redacted]` response masking covers it; `SubmissionForm.js` type list (`:55-80`). The JSON schema carries no `x-secret` marker (nothing reads it).

### Governed metadata
`GovernedObjectTypeMCPServer = "mcp_server"` added to `BuiltinObjectTypes()` (`services/governed_metadata/factory.go:35-41`), to `isValidManifestAppliesTo` (`models/plugin_manifest.go:112-115`) and to the enterprise validator; the detail page renders portal-visible governed metadata like the other types.

### Audit
Add `tyk-connections`, `mcp-servers`, `mcp-credentials` (UUID → `column:"id"`) to `snapshotTargets`. Sync-worker and broker mutations outside HTTP call `audit.Record` as `SYSTEM` (`mcp_server.imported|missing|resumed`, `mcp_credential.drift_applied|external_change|revoked`, …).

## 6. Service layout

```
services/tykmcp/
  interface.go        Service, DTOs, errors (ErrEnterpriseFeature, ErrDisabled, ErrCapabilityUnavailable,
                      ErrInvalidBundle, ErrNotBrokerable, ErrDashboardConflict, ErrInvalidState, ErrNotVisible)
  factory.go          RegisterEnterpriseFactory, IsEnterpriseAvailable
  community.go        stub
enterprise/features/tykmcp/
  init.go, service.go Deps{DB, Bus, Notifier, Audit, Config, NodeID, Version}; Start/Stop; Status()
  client/             Dashboard REST client (typed calls), one http.Client per connection with its own URL policy
                      (extracted from enterprise/features/webhooks/policy.go into pkg/netguard/policy.go, since the
                      webhooks identifiers are package-private), timeouts, no redirects, Proxy=nil, response caps,
                      jittered retry on 429/5xx for idempotent calls only
  probe.go            capability probe (§4)
  sync/               connection-leased poll engine (§7.1), diff + hash, policy refresh, credential reconcile
  registry.go         import/publish/grant/pin logic, bundle validation
  register/           proxy builders (remote, rest_to_mcp), dry-run, create/update with conflict rule,
                      minimal policy creator, handoff packages, link
  broker/             mint / drift / revoke / rotate / suspend
  report.go           access report
  events.go           bus topics
api/tykmcp_handlers.go, api/tykmcp_portal_handlers.go
```

`services.Service.InitTykMCP(cfg, version)` follows `InitWebhooks` (`services/service.go:92-111`), constructed after the bus is attached in both control and standalone modes; stopped in `Cleanup` before the webhooks stop block (`:339-345`). Node id `hostname-pid`.

### Event topics
`system.tyk_connection.{activated,disabled,degraded}`, `system.mcp_server.{imported,updated,missing,resumed,published,unpublished,registered,registration_handoff,linked}`, `system.mcp_credential.{minted,drift_applied,drift_pending,external_change,suspended,revoked,rotated}`, `system.mcp_access_grant.{granted,revoked}`. Payloads never carry secrets. The webhooks ingestor forwards them unchanged, which is how a platform team in a `catalogue`-mode org receives handoff packages.

## 7. Flows

### 7.1 Discovery: Dashboard → Studio (all modes)

**Scheduling.** The unit of work is a connection, not a request. A node claims a connection by CAS on the lease (`sync_lease_owner`, `sync_lease_until`: free or expired, or already this node's for a manual run) when `next_sync_at ≤ now`. Claiming does not bump `lock_version`, which guards the user-editable record only: a scheduled sync, "Sync now" or a probe must not make an open connection form stale. Probe findings are written as status columns without the bump, and `saveWithLock` leaves the scheduler's columns (lease, `last_sync_*`) alone so a save never clears a running sync's lease; the lease is `max(sync_interval, estimated run)` and is **heartbeat-extended every 25 requests**; a failed CAS aborts the run before any write. "Sync now" (`POST /api/v1/tyk-connections/:id/sync`, `execute`) sets `next_sync_at = now`, so whichever node polls next runs it (a local `wakeUp` only helps the local node). Multi-node safe by construction; single-node dev needs nothing.

**Run.**
1. `GET /api/mcps?p=0,1,…` until `pages` is reached (`p=-1` is not documented for this endpoint). For each doc: canonicalise, hash (unmasked), upsert `mcp_servers` by (`connection_id`, `info.id`). New rows: `origin=dashboard`, `is_active=false` (unless `auto_publish`), derived fields filled, `definition` stored masked. Changed hash: update derived fields, keep Studio-owned fields, emit `updated`; if `auth_mode`/`brokerable` changed, re-evaluate every live credential on that server (§7.4 drift). Not returned: `dashboard_state=missing`, unpublish, **suspend** its credentials, notify. Same id seen again after `missing`: `resumed`, but only after re-running the brokerable check and drift evaluation; a proxy recreated under a new id is a new asset.
2. `GET /api/portal/policies?p=-1` (documented for this endpoint) → refresh `tyk_policies`; a pinned policy that vanished or no longer covers the server gets `invalid_reason`, the server drops `brokerable`, admins are notified, and affected keys are handled per §7.4 (dangling ids removed; key suspended if it would be left without an access policy).
3. `full` mode: cache `GET /api/apis?p=-1` names in memory for the REST-to-MCP picker, filtered to OAS definitions client-side (the list mixes Classic and OAS).
4. Credential reconciliation (§7.4).
5. Write `mcp_sync_runs`; on transport error mark failed and back off (jittered, capped 30 min) without touching asset state; on 401/403 → `degraded`.

**Admin review → publish**: edit presentation, set `privacy_score`, add to tool catalogues, pin a bundle (§8.2), flip `is_active` (`mcp-servers:publish`). Published servers appear in the unified portal catalogue (§9).

### 7.2 Registration: Studio admin → Dashboard (`full` mode only)

Wizard at Admin → MCP Servers → "Register MCP server", two shapes:

- **Remote MCP server**: name, listen path (validated `^/[a-z0-9-/]+/$` and against the synced `listen_path`s; the real create's 400 is the authority since `dryRun` validates schema only), deployment target (§4a, when tags are known), upstream MCP URL, upstream auth (none / static header). The header value is entered in the form, sent in the create call, and **never persisted in Studio**: not on the asset, not in the masked definition. Consumer auth: `authToken` (default), `oauth21` with PRM authorization servers, or keyless with an explicit confirmation. Optional tool allow-list, picked from the upstream's own `tools/list` via **Discover tools** (`POST /mcp-servers/discover-tools`, see §10) or typed when Studio cannot reach the upstream; typed names the server does not offer are flagged. The wizard sends the discovered list with the create (`discovered_tools`, administrators only, never from a submission); Studio stores it as tool primitives marked `discovered`, since an allow-everything definition names no tools. `applyDefinition` keeps them on every sync and push while the definition names no tools; once it does, the definition wins and discovered tools only lend their descriptions.
- **REST API to MCP** (only when `rest_to_mcp_supported`): pick a Tyk OAS API, choose operations (from `GET /api/apis/oas/{id}`), per-tool name/description/annotations. Studio builds `x-tyk-mcp-server.primitives[]` and `upstream.url = tyk://<id>/mcp`.

Sequence: build → merge the connection's API template when one is set (§5 `template_id`) → `POST /api/mcps?dryRun=true&expand=true` (errors surfaced verbatim) → confirm → `POST /api/mcps` → read `ID` (fall back to `Meta`) → `GET /api/mcps/{id}` → upsert `origin=studio` → optional policy create + pin → publish.

Edits: Dashboard is the source of truth. The edit form is offered for `studio`/`submission` origin and, behind an explicit confirmation, for `dashboard` origin. Before `PUT /api/mcps/{id}` Studio re-fetches the live doc, compares its hash with the one the form loaded, refuses on mismatch (`ErrDashboardConflict`, 409, "reload"), and **splices the live `upstream.authentication` block back into the outgoing document** so the masked `***` is never pushed. Deleting a `studio`-origin server revokes its credentials, then `DELETE /api/mcps/{id}`; `dashboard`-origin servers can only be unpublished.

### 7.3 Community registration: Portal → approval → Dashboard

Reuses the submission pipeline with a platform-defined resource type `mcp_server` and schema:

```json
{"type":"object","required":["name","description","kind","connection_id"],
 "properties":{
   "name":{"type":"string"},"description":{"type":"string"},
   "kind":{"enum":["remote","rest_to_mcp"]},
   "connection_id":{"type":"integer"},
   "upstream_url":{"type":"string","format":"uri"},
   "upstream_auth_header_name":{"type":"string"},
   "upstream_auth_token":{"type":"string"},
   "source_api_id":{"type":"string"},
   "consumer_auth":{"enum":["auth_token","oauth21","keyless"]},
   "authorization_servers":{"type":"array","items":{"type":"string","format":"uri"}},
   "transport_notes":{"type":"string"},
   "suggested_listen_path":{"type":"string"},
   "gateway_tags":{"type":"array","items":{"type":"string"}}}}
```

The portal form lists connections whose mode is `full` or that have `accept_handoffs`; the `gateway_tags` control follows §4a (hidden when the connection knows no tags, validated server-side against the known set). The reviewer may change the tags before approval; the handoff package carries them as the requested deployment target. States unchanged. Reviewer actions:

- **Test** (`POST /api/v1/submissions/:id/test`): a Dashboard `dryRun` of the rendered definition only. Studio does **not** contact the submitter-supplied `upstream_url` itself (that would be a reviewer-triggered SSRF against a portal-user-controlled URL); reachability is Tyk's concern once the proxy exists.
- **Approve on a `full` connection** is two-phase because `POST /api/mcps` is not idempotent and runs outside any DB transaction:
  1. Create the proxy (§7.2) and write `tyk_api_id` onto the submission row (`plugin_instance_id`-style column reuse: `external_resource_id`) in its own short transaction.
  2. Run the existing approval transaction, creating the `mcp_servers` row (`origin=submission`, owner = submitter, `community_submitted`, `privacy_score = final_privacy_score`, unpublished unless the reviewer ticks publish).
  A retry after a failure between 1 and 2 finds `external_resource_id` set and skips the create; a retry after a failure inside 1 first looks for a proxy with the same `info.name` + listen path and adopts it before creating.
- **Approve on a `catalogue`/`broker` connection**: create the `mcp_servers` row with `dashboard_state=pending_platform` (no `tyk_api_id`; not publishable, not bindable), emit `registration_handoff`, and offer the **handoff package** download: the ready-to-`POST` OAS definition, the requested policy shape, submitter contact. When the platform team creates the proxy, sync surfaces "Link to imported server" (`POST /mcp-servers/:id/link`, `execute`); Studio suggests candidates by `info.name` equality but never links silently.

Update proposals reuse `is_update`; on approval Studio applies the diff via the §7.2 edit rules.

### 7.4 Credentials: minting, drift, revocation

**Pre-conditions.** Binding a server to an App requires: `brokerable` (Studio never brokers OAuth, JWT, mTLS, keyless or custom-auth servers; the App builder does not offer them, the portal shows no Build app for them, and `ValidateMCPServerBindings` refuses with `ErrMCPServerNotBrokerable`, decided 2026-09-17), `is_active`, `dashboard_state=active`, visible to the caller's teams (a new `AccessibleMCPServerQuery` checked in `createUserApp`/update paths, like the handler-side `GetAccessibleLLMs` check in `api/common.go:376-412`; `ErrResourceNotAppGranted` is *not* the right error, it means a plugin type is not app-granted), and the privacy rule `mcp_servers.privacy_score ≤ max LLM privacy score` (extend `validatePrivacyScoresWithPluginResources`). App approval stays the existing credential activation, which also writes `mcp_access_grants` (and every later binding change does too).

**Minting** is per (App, connection), on demand by the App owner after activation (portal App page, one "Get access key" per connection) or by an admin (`mcp-credentials:execute`). Plaintext is never stored: it is returned once. Steps:

1. Insert the ledger row with `status=minting` under the partial unique index; a concurrent second mint fails here before any Dashboard call.
2. Compute `desired_policy_ids` (ordered union of bundles of the App's servers on this connection); validate composition (§8.2); non-brokerable servers are excluded and reported; if none remain, delete the row and return `ErrNotBrokerable`.
3. `POST /api/keys` with `{apply_policies, alias (key_defaults alias prefix + "app:<app id>"), meta_data:{studio_app_id, studio_app_name, studio_user_id, studio_connection_id, studio_credential_id, studio_version}, tags:["ai-studio"], expires (epoch, from key_defaults; 0 = never), enable_detailed_recording, is_inactive:false, org_id (when the connection has one)}` (`buildSession`). No inline `access_rights`, no inline limits; on a Tyk Gateway connection the rights are inline instead, with `rate 0` and `quota_max -1`. The metadata holds no e-mail address or other personal data beyond the owner's Studio user id: Dashboard users and analytics can read key metadata. There is no `studio_agent_id`: an agent's key belongs to the agent's own App, so `studio_app_id` names the agent. The only other metadata key is `studio_policy_order` (Off at a Dashboard, below).
4. On success: store `tyk_key_hash` (and `tyk_key_plain_token` when the response `key_id` is not a hash), `expires_at` from `data.expires`, `applied = desired`, `status=active`, audit, event; return `{key, endpoint docs}` once with `Cache-Control: no-store`. On failure after the Dashboard call returned a key: delete that key, mark the row `failed`.

**Endpoint docs**: per server `endpoint_url`, header to send, an `mcp-remote` snippet; for OAuth 2.1 servers the PRM URL and authorization servers instead of a key; for keyless servers "no credential needed".

**Drift** (`desired ≠ applied`) arises when a bundle is re-pinned, the App gains/loses a server on this connection, or a pinned policy vanishes. Evaluated synchronously on those actions and on every sync:
- **Narrowing**: removing policy ids, swapping a consumption policy, or swapping the *access* policy of a server the key already reaches (one atomic PUT so the key is never left without an ACL). Applied immediately via `GET /api/keys/{hash}?hashed=true` → replace Studio-owned ids, keep `external_policy_ids` → `PUT /api/keys/{hash}?hashed=true`; audit `drift_applied`; owner notified.
- **Widening**: an access policy covering a `tyk_api_id` the key did not reach before. `drift=pending_widen`, admins notified; applied on `POST /mcp-credentials/:id/apply-drift` (`execute`) or immediately when the actor who caused it holds `mcp-credentials:execute`. Only the servers that reach a new proxy are held (`withoutNewProxies`): the rest of the change is written at once. If nothing else is left, the key is suspended (`no_access_policy`) and resumed after the approved rights are written. A server whose newly pinned access policy also reaches another proxy keeps its previous access policy, with the new plan.
- **Vanished pinned policy**: dropped from the PUT body immediately; if the key would then hold no access policy, `is_inactive:true` (`suspended`, reason `no_access_policy`) rather than a key with no ACL.
- **Expiry**: fixed at creation; only via rotate.

**Reconciliation on sync**: `GET /api/keys/{hash}?hashed=true` per live credential. 404 ⇒ `revoked`, reason `deleted_on_dashboard`, grants closed, owner notified. `apply_policies` differs from `applied ∪ external`: ids that belong to a pinned bundle are adopted into `applied`; ids that belong to no bundle are recorded as `external_policy_ids` and reported (`external_change` audit + event) but **never removed**, so Studio and a Dashboard operator do not ping-pong. Drift is then re-evaluated on Studio-owned ids only.

**Suspend / revoke** (`broker.go`). `appBlockedReason` says whether an App may hold a working key: its agent is active, the App is active, its credential is on and it is not orphaned. `followApp` brings a key in step with that: suspended while the App is blocked, resumed when that was the only reason, revoked when the App is gone. It runs in the request that changes the App, credential, user or agent (`SyncAppGrants`), and for every live key at each sync.
- **Order in core** (`services/app_mcp.go`): callers defer `syncAppMCPGrants` or call it last, so ending OAuth tokens and telling the edges never wait for Tyk. One call waits at most 30 s for all its Apps (`mcpGrantSyncTimeout`). A change of several Apps (user disabled or deleted, project archived or unarchived, tool updated, `POST /apps/bulk`) runs in `SyncMCPGrantsOnce`: it collects the Apps in the context and makes one call for all of them after the change, also if the change fails part way. A change of a project's assets makes one call with all its Apps. A new budget start date or a budget reset of a project still makes one call per member App. A failure is logged, not returned; a key that could not be switched off stays `active` with `last_error`.
- **Off at a Dashboard** means `is_inactive` and no policies: Tyk decides from the policies whether a key is active. The policies stay on the row (`applied`, `external`), and the key keeps their rights inline, because a key with neither policies nor rights may use every API. `putSession` refuses to write such a key. The order of the policies is kept in the key's `meta_data.studio_policy_order` (a list of policy ids), because in another order they can give other limits. Switching the key on restores that order if the policies are still the same, and removes the entry. If none of the key's APIs exists, it cannot be switched off (`errNoRightLeft`); it reaches nothing meanwhile, and each sync tries again.
- **Every switch-off is read back.** `revoke_mode=switched_off` on a suspended row means that a read showed the key to be off. The API shows this as `tyk_confirmed`.
- **Resume** (`resumeWithAccess`): the policies are worked out first and written in the change that switches the key on. An aggregator is narrowed before and widened afterwards. With nothing left to grant, the key stays suspended with `no access policy remains on the key` and returns by itself.
- **Suspend reasons decide who resumes:** `app credential inactive` follows the App. A reason typed by an administrator that equals one of AI Studio's own is stored with the prefix `by an administrator:`. A key switched off at Tyk (`switched off on the …`) becomes active again if it is switched on there.
- **Revoke** (`revokeKey`): the row is marked `revoke_mode=requested` first, so no other change of the key starts. Then delete and read; if Tyk refuses, switch off. If that fails too, the row stays live as `requested`, and every sync tries again.
- **Second look:** a revoked key is looked at again (`recheckRevoked`) until no change that was under way can still arrive (12 request timeouts after the revoke). At most 100 keys per pass: the 50 revoked last, and those that have waited longest.
- **Disabled connections** are not synced, but `finishKeys` goes on switching off or ending keys that no read has confirmed. It resumes none.
- **Whose key is it:** Studio changes or deletes a key only if its `meta_data.studio_credential_id` names the credential. Tyk's usual key hash has 32 bits, so another key can have the hash of one that is gone.
- **Unreadable key id** (`errKeyIDUnreadable`): `CloseCredential` marks the row revoked after an administrator confirmed the deletion (`key_deleted_in_tyk`), audited as "Close MCP credential without checking its key".
- **Stored key ids** (where Tyk does not hash keys) that are not encrypted are encrypted at start (`encryptPlainKeyIDs` in `models/credential_sweep.go`). Error texts are cleaned of keys once an hour per connection (`maskStoredErrors`).
- **Key settings** (`key_settings.go`): the capabilities `key_update_by_hash` and `key_delete_by_hash` come from a throwaway key, because the Dashboard looks for the key before it looks at the setting. A mint for an agent on a Dashboard requires the first (`requireKeyCanBeSwitchedOff`).
- **Portal texts** (`api/portal_mcp_errors.go`): errors that quote Tyk or the network are replaced; AI Studio's own are kept.

**Rotate.** Mint new (steps 1–4, allowed because the old row moves to `status=rotating_out`, excluded from the unique index), then revoke old. No grace window in v1.

## 8. Policies and bundles

### 8.1 Classification on sync
`mcp_api_ids` = `access_rights` keys that are MCP proxy ids on this connection. Partition flags from `partitions`; a policy with no partitions is "all-in-one".

### 8.2 Bundle validation (`ErrInvalidBundle` with reasons)
- Exactly one access pin; it must reference this server's `tyk_api_id` and be non-partitioned or `acl=true`.
- Consumption pins: partitioned with `rate_limit` and/or `quota` (`complexity` allowed, `acl` not). Referencing another proxy is a warning.
- `per_api` cannot be combined with any other pin, and an App whose bundles mix `per_api` with anything else is refused at mint with the servers named. **Verified 2026-09-16 on Dashboard 5.14 + Gateway EE:** the Dashboard refuses a policy that mixes `per_api` with `acl`, `rate_limit` or `quota` (`400 'per_api' can be set to true only if 'quota', 'rate_limit' and 'acl' partitions are set to false`) and the Gateway refuses a key that carries a `per_api` policy next to a partitioned one (`403 cannot apply multiple policies when some have per_api set and some are partitioned`); Studio's messages quote these.
- **Per server** (`limitsAllow`): for every live App key with the server, the new bundle is compared with today's, for a new key and for the key as it is. `ErrInvalidBundle` if a server could no longer come on a key, would get more than its own limit, or would get one that cannot be worked out, unless that is so with today's bundle, too. If a key with outside policies cannot be read or was changed at Tyk since the last sync, a changed bundle is refused (`ErrDashboard`, `ErrConflict`), and so is one with which a key would have a policy that Studio cannot read (`ErrInvalidBundle`). One such key therefore blocks bundle changes on every server it has, also for the other Apps with that server. Today's bundle is always accepted.
- Composition warning when two all-in-one policies are unioned (Tyk takes the most permissive rate/quota); UI copy recommends partitioned bundles.
- `is_inactive` on any pinned policy inactivates every key using it (Tyk ORs them): warning on the pin.

### 8.3 Each server's own limit (Dashboard connections)
Tyk applies a plan to the whole key. `planKey` (`server_plans.go`) says which policies a key needs, and in which order, for every server to get its own limit:
- **Own limit** (`ownLimit`), per part (rate, quota): the one in the server's access policies; else the strictest of its plans, of other policies on the key that name it and of outside policies that limit the whole key.
- **Limits-only policies**: where Tyk would apply another limit, each server on the key gets a policy that names its API, grants nothing and states rate and quota ("none" written out). Tags `ai-studio-limits` and `ai-studio-limits-<owner>` with the connection's random marker (`gateway_owner_id`). They are found by content, shared across Apps, never changed (another limit is another policy) and never pinned. Studio saves again or deletes only those with its own marker.
- **Not reachable**: what is new on a key is refused if a server would get more than its own limit; stricter is allowed with a lasting `last_error` that starts with `Limits:` (`KeyLimitsNote`). What is on a key already stays. As long as neither its servers nor its plans change (`plans_fingerprint`), the order of its policies stays, too.
- **Without policy write** (broker mode), or when a policy cannot be made: the policies are ordered so that the strictest plan counts for the servers without a limit in their access policy. If there is no strictest one, the plan that counted before goes on counting.
- **Order**: Dashboard keys are compared and written with the order of their policies. A key that is switched on without a known order, and has outside policies, gets the strictest plan that Studio can read.
- **Used quota** (`prepareQuota`, `key_counters.go`): a key write sends `suppress_reset=1` when no API that stays on the key gets another limit. Otherwise the key must take the new limit without losing the count: Studio saves its own limits-only policy again, unchanged, so that it is newer than the key. It never saves an administrator's policy for this. Without a limits-only policy that is new on the key (broker mode, the App's only server, or a server that gets the plan another one on the key has), the quota is kept only if another policy on the key is newer than the key. It also starts again if Studio cannot tell how new the policies are.
- **Cleanup** (`removeUnusedLimits`): after a sync that read every key, a limits-only policy that has been on no key for 10 minutes is deleted, never in the sync that took it off. Deleting a connection tries all of its policies once, for up to 30 s in total. `DeleteConnection` returns what is left (`policies_left_at_tyk`): policies that grant access or lack Studio's tags, failed deletions, and all of them while a key may still be on or Studio may not write policies.
- **Cost**: one more read per key write. When a limit changes or a server joins, and no policy is newer than the key, one of Studio's limits-only policies is saved again (once for all keys with that policy, a second time if Tyk's whole-second times cannot tell which is newer). The check of a changed bundle reads each of the server's App keys that has outside policies, for the order of its policies. A sync reads all policies in one list, as without them.
- Two AI Studios on copies of one database have the same marker and take each other's policies for their own.

### 8.4 Minimal policy creator (`full` mode, `mcp-servers:execute`)
Creates only partitioned policies:
- **Access policy**: name, this server's `tyk_api_id` in `access_rights` with `versions:["Default"]`, `partitions.acl=true`, `active=true`, `tags:["ai-studio","studio-managed"]`, `meta_data.studio_connection_id`. Per-primitive allow/block lists are **not offered**: verified 2026-09-16 on Dashboard 5.14, `mcp_primitives` and `json_rpc_methods` inside an access right are rejected (`403 Request body malformed`) and `mcp_access_rights` (like any unknown field) is accepted and silently dropped, so nothing persists. The creator writes plain `access_rights` and links to the Dashboard for primitive-level rules; re-check on 5.15+ before offering them.
- **Consumption policy**: name, `partitions.rate_limit`/`quota`, `rate`/`per`, `quota_max`/`quota_renewal_rate`, optional `key_expires_in`.
`POST /api/portal/policies`, refresh cache, pin in one action. Studio-managed policies may be edited (PUT with the same conflict rule); foreign policies link to the Dashboard.

## 9. Portal, App and admin surfaces

### Portal (`/common`)
- Unified catalogue type `mcp_server`: `GET /common/catalog` items `{type:"mcp_server", attributes:{…, kind, auth_mode, endpoint_url, primitives (names, per-primitive auth), brokerable, access_granted_via_app:true}}`. `api/portal_catalog_query.go`: add an `AccessibleMCPServerQuery` source (tool-catalogue join) to the `UNION ALL`; the MCP source carries `catalogueType: tool`, so `catalog=tool:<id>` filters apply to it like to tools. `access_granted_via_app` is `brokerable`, so the portal's Build app button and the App builder's picker skip servers Studio does not broker. Facets: `counts.mcp_server`, kind = `remote|rest_to_mcp`.
- Detail `GET /common/catalog/mcp-servers/:id` (404 when not visible): About, Primitives (with auth badges), How to connect (endpoint, auth mode, OAuth PRM info), Governance, Your apps.
- App builder: "MCP servers" picker; `?mcp_server=<id>` deep link; privacy feedback.
- App page: "MCP access" section grouped by connection: bound servers, credential status, "Get access key" / "Rotate" / "Revoke" per connection, endpoint docs, OAuth/keyless instructions.
- Submission form: "MCP server" type.
- `/common/system.features.feature_tyk_mcp`.

### Admin (`/api/v1`, annotated in `api/api.go`)
| Route | Permission |
|---|---|
| `GET/POST /tyk-connections`, `GET/PATCH/DELETE /tyk-connections/:id` | `tyk-connections` r/w/d |
| `POST /tyk-connections/:id/{activate,disable,probe,sync}` | `tyk-connections:execute` |
| `GET /tyk-connections/:id/policies`, `GET …/apis` | `tyk-connections:read` |
| `POST /tyk-connections/:id/policies`, `PATCH …/policies/:pid` (minimal creator, `full` only) | `mcp-servers:execute` |
| `GET/POST /mcp-servers`, `GET/PATCH/DELETE /mcp-servers/:id` | `mcp-servers` r/w/d |
| `GET /mcp-servers/:id/prepare-aggregator` (`{needed, reason}`) | `mcp-servers:read` |
| `POST /mcp-servers/:id/prepare-aggregator` | `mcp-servers:execute` |
| `POST /mcp-servers/:id/{activate,deactivate}` | `mcp-servers:publish` (refuses unless `dashboard_state=active` and `privacy_score` set) |
| `PUT /mcp-servers/:id/bundle`, `PUT /mcp-servers/:id/catalogues` (`{tool_catalogue_ids: [numbers]}`) | `mcp-servers:write` |
| `POST /mcp-servers/register` (`?dry_run=1`), `POST /mcp-servers/discover-tools`, `POST /mcp-servers/:id/push` (`?dry_run=1`), `POST /mcp-servers/:id/link` | `mcp-servers:execute`. `accepted_upstream_audiences` (register, push) and `jwt_policy_id` (register) are for administrators only, dry runs included (403) |
| `GET /mcp-servers/:id/handoff` | `mcp-servers:read` |
| `GET /mcp-credentials`, `GET /mcp-credentials/:id` | `mcp-credentials:read` |
| `POST /mcp-credentials {app_id, connection_id}`, `POST /mcp-credentials/:id/{rotate,suspend,resume,revoke,apply-drift}` | `mcp-credentials:execute` |
| `GET /mcp-access-report?connection=&server=&user=` (JSON) | `mcp-credentials:read` |
| `GET /tyk-mcp/status` | `authz.AnyAdmin`; 200 `{available:false}` in CE/disabled |
| `GET /tools/import/tyk/connections`, `GET …/connections/:id/apis?q=`, `GET …/connections/:id/apis/:api_id` | `tools:write` — the Tools import wizard (`features/Tools.md`) reads a Dashboard through a connection without needing the Sensitive `tyk-connections` permission; slim connection projection (no token hint), `ListSourceAPIs`, and `GetSourceAPIDocument` (OAS with `upstream.authentication` and credential-looking header transforms masked). Added 2026-09-17 when the old `providers/` import driver was removed. |

RBAC (`pkg/authz/catalogue.go`, `Actions[0]` must be `read`): `tyk-connections` (Settings, `crudx`, Sensitive, Privileged), `mcp-servers` (Context management, `crudxp`), `mcp-credentials` (AI Portal, `crudx`, Sensitive, Privileged). Frontend: constants in `admin/rbac/permissions.js`, nav in `Drawer.js` (Settings → Tyk Connections; Context management → MCP servers, `exact` on the parent path; Portal administration → MCP credentials), descriptors in `admin/routes.js`, soft-gated (mounted in CE, page shows the enterprise prompt). Audit action names in `enterprise/features/audit/actions.go` for `register`, `push`, `link`, `apply-drift`.

Admin pages, built on the platform's list/detail/form primitives (`DataTable` + `useListQuery`, `TitleBox`/`PrimaryButton`, `Section`, `RelationshipPicker`, `EmptyStateWidget`, `FeedbackSnackbar`, `DeleteConfirmationDialog`; restyled 2026-09-17 after the UX review): `TykConnections.js` + `TykConnectionForm.js` (page-level form with probe panel and the API template field), `MCPServers.js`, `MCPServerDetail.js` (definition viewer, bundle editor, tool-catalogue picker, primitives, credentials using it), `MCPServerRegister.js`, `MCPCredentials.js` (ledger with drift filter, access report). Portal: `AssetDetail.js` `mcp_server` branch + `DETAIL_PATHS`, `CATALOG_TYPES.MCP_SERVER` in `portal/utils/catalog.js`, App builder/detail changes.

## 10. Security

- **URL policy** (extracted from `enterprise/features/webhooks/policy.go` into `pkg/netguard/policy.go` so both features share it; identifiers there are package-private today): http/https only, no userinfo, no fragment, deny internal ranges and `localhost/.local/.internal`, resolved-IP re-check in `DialContext.Control`, `Proxy=nil`, no redirects, re-validated before every call. One `http.Client` per connection carrying that connection's `allow_internal_host` exemption (setting it needs `tyk-connections:execute`, shown as a warning chip). `TYK_MCP_ALLOWED_HOSTS` (exact or `.suffix`) and `TYK_MCP_DENIED_HOSTS` (always wins). Dev stack: `host.docker.internal:3000` via `allow_internal_host`.
- **Studio calls a user-supplied MCP upstream in one place only**: tool discovery in the admin registration wizard (added 2026-09-29; the original v1 rule was no calls at all). `POST /mcp-servers/discover-tools` (`mcp-servers:execute`) takes the URL and upstream header from the administrator's own wizard input, calls `initialize` + paged `tools/list` over Streamable HTTP at `base + /mcp` (the path the Gateway uses) through `pkg/mcpintrospect` (mcp-go client, 8 MB response cap, 1,000 tools, 50 pages), under a URL policy built from `TYK_MCP_ALLOWED_HOSTS`/`TYK_MCP_DENIED_HOSTS` with no internal-host exemption by default (a connection's `allow_internal_host` covers only its Dashboard). The wizard's **Allow internal host** switch (`DiscoverToolsInput.allow_internal_host`, administrators only: `api.allowInternalHostUpdate` answers 403 to anyone else; w4e) adds the upstream's host to that policy's exempt hosts for the call; every other host stays under the policy. It is stored on the server (`RegisterInput.allow_internal_host` → `mcp_servers.allow_internal_host`, set by `adoptRegistered` for Studio registrations only, never from a submission), returned in the administrator shape (`MCPServerResponse.allow_internal_host`) and changed with `PATCH /mcp-servers/:id` (`ServerPatch.allow_internal_host`, administrators only); the server's detail page shows it with the shared `AllowInternalHostSwitch`. No redirects, `3 × TYK_MCP_REQUEST_TIMEOUT` overall. The auth value is used for the call and never stored or echoed. Failures are 502 `ErrUpstreamDiscovery` (401/403 get a hint to check the header) or 422 `ErrURLPolicy`; the wizard falls back to typed names. The reviewer-triggered case in §7.3 still never contacts a submitter's upstream, and the portal submission form has no discovery.
- **Secrets at rest**: `dashboard_access_token`, `tyk_key_plain_token`, submission `upstream_auth_token` encrypted; hooks refuse to save without `TYK_AI_SECRET_KEY`; column names match the audit redaction fragments and a test proves it. Minted key plaintext never persisted; upstream auth header values never persisted; `definition` stored masked.
- **Redaction in DTOs**: no `dashboard_access_token`; `upstream_url`, `raw` policy JSON and `definition` are admin-only.
- **Least privilege on the Dashboard**: documented user permission recipes per mode; admin secret never accepted.
- **Outbound hygiene**: per-connection rate limit (10 rps default), timeouts (10 s reads, 30 s writes), 8 MB response cap, retries only on idempotent calls, circuit breaker → `degraded`.
- **Portal authorisation**: ownership + team visibility checked server-side on every portal action (portal routes are not role-governed).
- **Approval boundaries**: connection activation, widening drift, registration pushes, policy creation and links are `execute` on Sensitive+Privileged resources; four-eyes optional.

## 11. Configuration

| Env | Default | Purpose |
|---|---|---|
| `TYK_MCP_ENABLED` | true (ENT) | master switch (can only disable) |
| `TYK_MCP_SYNC_MIN_INTERVAL` | 60s | floor for per-connection interval |
| `TYK_MCP_REQUEST_TIMEOUT` | 10s | Dashboard reads (writes 30s) |
| `TYK_MCP_ALLOWED_HOSTS`, `TYK_MCP_DENIED_HOSTS` | empty | URL policy |
| `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR` | true | four-eyes on activation; false lets the creator activate |
| `TYK_MCP_SYNC_RUN_RETENTION` | 720h | |

`/common/system` gains `feature_tyk_mcp` = `tykmcp.IsEnterpriseAvailable() && Status().Enabled`.

## 12. Edge cases and failure handling

| Case | Behaviour |
|---|---|
| Dashboard < 5.13 (no `/api/mcps`) | probe `mcp_supported=no`; connection saved, not activatable |
| Dashboard 5.13/5.14 (no `x-tyk-mcp-server`) | REST-to-MCP hidden in wizard and submission form |
| Unhashed keys on the Dashboard | plaintext key id stored encrypted; key ops without `hashed=true` |
| Change or delete by hash not allowed | found by the key settings check (§7.4), or on the first refusal. Without delete, a revoked key is switched off; without change, a key cannot be suspended or narrowed |
| Proxy deleted on Dashboard with live keys | `missing`, unpublished, keys suspended, owners + admins notified; same id reappearing resumes after re-check; new id = new asset |
| Pinned policy deleted on Dashboard | dropped from keys; key suspended if left with no access policy; server not brokerable; admins notified |
| Policy limits edited on Dashboard | nothing to do (Tyk applies dynamically); cache refresh |
| Policy added to a key on the Dashboard | preserved as `external_policy_ids`, reported, never removed |
| App bound to servers on two connections | one credential per connection; App page groups by connection |
| Org mismatch | `degraded`, no writes |
| Connection deleted | needs zero live credentials, or explicit "revoke all N keys"; assets soft-deleted; grants closed |
| App owner leaves (orphaned App) | existing orphan flow suspends; reassignment resumes |
| Two Studio nodes | connection lease CAS + heartbeat |
| Dashboard 429 | backoff honours `Retry-After`; run marked partial |
| Keyless proxy | catalogued and publishable; not brokerable, so not bindable to an App and no Build app in the portal; detail page says no credential is needed |
| OAuth 2.1 / external OAuth / JWT / mTLS proxy | catalogued and publishable; not brokerable, so not bindable and no Build app; detail page shows PRM / authorization servers and how to connect directly |
| Mixed schemes | `auth_mode=mixed`; brokerable only if a token or basic scheme is among them |
| Per-primitive `ignoreAuthentication` / scopes | shown per primitive; proxy-level `auth_mode` unchanged |
| `per_api` in a bundle | refused at pin/mint |
| `TYK_AI_SECRET_KEY` unset | service disabled; no writes possible; status says why |
| Community Edition | tables migrate but are unused; status 200 `{available:false}`, other routes 403; nav hidden |
| Gateway config snapshot | MCP servers not shipped to Studio gateways; `app_mcp_servers` not in `AppConfig` |
| Segmented gateways, MDCB unreachable | tags fall back to `known_gateway_tags` plus the tags seen on synced proxies (union, marked "unverified"); the control still renders; `mdcb_read` degraded |
| Proxy tagged for a data plane that no longer exists | admin review warning; portal detail shows the tags unchanged |
| MDCB configured, all data planes untagged | control hidden; definitions created without `gatewayTags` |

## 13. Later phase (design sketch): Studio as MCP client

Goal: chat sessions and agents use a Tyk MCP server's tools under the calling App's identity.
- New Tool type `MCP` referencing an `mcp_servers` row; operations = discovered tools, refreshed by `tools/list`.
- MCP client via `mark3labs/mcp-go` `client` package (the module is a dependency for the server side; the client package is not imported anywhere yet), Streamable HTTP, `Mcp-Session-Id` per chat session.
- Needs a **Studio-held** key per App (`alias …:chat`, stored encrypted, a separate ledger row with `purpose=chat`), distinct from the user-held key v1 never stores. The v1 ledger's `purpose` column is reserved for this.
- Tool filters/guardrails run on arguments and results like REST tools (`scripting.NewFilterRunner`); privacy rule unchanged.

## 14. Follow-ups after v1

- Consumption tiers per asset (named alternative bundles; picker in the App builder; recorded on the binding).
- Discovery probe key (`tools/list` through the proxy to enrich `primitives` for remote servers) — deferred because it is itself a long-lived credential to protect.
- Rotation grace window; CSV export of the access report.
- Auto-link handoff rows by a Dashboard tag convention.
- ~~Dashboard MCP analytics on the App usage page.~~ Done another way: the
  Gateway's MCP analytics records reach Studio through Tyk Pump, for both
  connection kinds. See `features/TykMCPAnalytics.md`. Backfilling from the
  Dashboard's `/api/activity/mcp/*` remains a follow-up there.
- Tyk Developer Portal awareness; governed-metadata schema pack for MCP servers.

## 15. Delivery plan

| # | Milestone | Deliverable | Tests |
|---|---|---|---|
| M1 | Contract + connection | `services/tykmcp` contract/stub, `tyk_connections` model + refusing hooks, `pkg/netguard/policy.go` extraction (webhooks switched to it), enterprise client + probe, optional MDCB client (`/dataplanes` extraction that drops `api_key`), admin CRUD/activate/probe routes + RBAC rows, `feature_tyk_mcp`, Connections page incl. MDCB section, known tags and per-tag base URLs | URL policy table; probe classification against `httptest` fake Dashboard and fake MDCB; a test asserting the stored `data_planes` never contains `api_key`; CE 403 vs ENT; encryption round-trip; **audit redaction test for every secret column**; hook refuses without key |
| M2 | Discovery sync | `mcp_servers`, `tyk_policies`, `mcp_sync_runs`, connection lease engine with heartbeat, paging, hashing/masking, missing/resume, MCP Servers admin pages, publish gate, teams | engine tests on the shared-cache SQLite DSN (`file:<test>?mode=memory&cache=shared`, `SetMaxOpenConns(1)`); fake Dashboard fixtures from the scratchpad docs examples; a Postgres run of the sync; two-node lease contention test |
| M3 | Portal asset class | catalogue source with optional catalogue columns, detail endpoint/page, App binding + visibility + privacy rule, `mcp_access_grants` on activate and on update, App page section, governed-metadata object type | `api/portal_catalog_*` tests, App service tests, Jest for `AssetDetail`/builder, Playwright `mcp-portal.spec.ts` |
| M4 | Bundles + broker | pins + validation, insert-first mint, reveal-once, drift engine (narrow/widen/external), suspend/revoke with verify-GET/rotate, reconciliation, ledger UI, access report; **live verification of `per_api` mixing and of the MCP policy ACL fields on a 5.13+ Gateway** | broker tests incl. hashed/unhashed, delete-by-hash unavailable, 404 on reconcile, external ids preserved, concurrent mint; audit records asserted |
| M5 | Registration (admin) | wizard (remote + REST-to-MCP) with the deployment-target control, dry-run, create/edit with hash conflict + upstream-auth splice, delete, minimal policy creator | fake Dashboard asserting request bodies (no `***` ever sent; `gatewayTags` present exactly when chosen); live smoke against `localhost:3000` behind `TYK_MCP_LIVE_TESTS=1` |
| M6 | Community registration | submission type + schema + encrypted field + redaction, review/test (dry-run only)/approve two-phase (full) and handoff (catalogue/broker), link, handoff package + event | `services/submission_*` tests; retry-after-partial-failure tests; webhook delivery of `registration_handoff` in the webhooks E2E harness |
| M7 | Docs + polish | `features/TykMCP.md`, `docs/site/docs/tyk-mcp-integration.md`, Dashboard permission recipes per mode, dev-stack recipe, changelog | docs build; VitePress angle-bracket rule |

Critical files (representative): `services/tykmcp/*`, `enterprise/features/tykmcp/*`, `pkg/netguard/policy.go`, `models/tyk_connection.go`, `models/mcp_server.go`, `models/mcp_credential.go`, `models/app.go`, `models/submission.go`, `services/app.go`, `services/submission_service.go`, `services/governed_metadata/factory.go`, `models/plugin_manifest.go`, `api/api.go`, `api/tykmcp_handlers.go`, `api/portal_catalog_query.go`, `api/portal_catalog_handlers.go`, `api/auth_handlers.go`, `pkg/authz/catalogue.go`, `enterprise/features/audit/{diff,actions}.go`, `main_enterprise.go`, `services/service.go`, `ui/admin-frontend/src/{admin/pages/*, admin/routes.js, admin/components/layout/Drawer.js, admin/rbac/permissions.js, portal/utils/catalog.js, portal/pages/AssetDetail.js, portal/pages/SubmissionForm.js, routes/PortalRoutes.js}`.

Reused: webhooks engine claim/lease shape and backoff (`enterprise/features/webhooks/{engine,backoff,redact}.go`), `secrets.EncryptValue/DecryptValue`, `NotificationService.NotifyDirect`, `eventbridge` bus, submission pipeline, `models.AccessibleXQuery` pattern, `PaginationControls`, `AssetCard`, `PublishSwitch`, `<Can>`/`<RequirePermission>`, `apitest` helpers, the webhooks enterprise API test harness (`api/webhook_handlers_enterprise_test.go`) as the fake-Dashboard template.

## 16. Verification (end-to-end, on the local stack)

1. Dev stack `FRONTEND_PORT=3100 STUDIO_PORT=8090 make dev-ent` (already remapped in this worktree); Tyk Dashboard 5.14 on `:3000`, Gateway EE on `:8080`. Create a connection to `http://host.docker.internal:3000` with the Dashboard user's access key, mode `full`, `allow_internal_host=true`, `gateway_base_url=http://localhost:8080`. Expect probe: `mcp_supported=ok`, `rest_to_mcp_supported=no` (5.14), `mcp_write`/`policies_write`/`keys_write` `unverified`.
2. Register a remote MCP proxy from Studio (a local `mcp-go` example server reachable from the Tyk gateway container); confirm it at `GET localhost:3000/api/mcps` and in Studio as `origin=studio`; capabilities flip to `ok`.
3. Create an access policy + a consumption policy with the creator; pin; set privacy score; publish; grant Default team.
4. As a portal user: find it in Browse, build an App with it and an LLM, get approved, "Get access key" for the connection; connect `npx mcp-remote http://localhost:8080/<listen>/mcp --header "Authorization: <key>"` and run `tools/list`. Confirm on the Dashboard the key carries both policies, `meta_data.studio_app_id`, `tags:["ai-studio"]`, and `expires` matches the ledger.
5. Edit the consumption policy's rate on the Dashboard: no Studio change, limit changes. Re-pin a different consumption policy: key updated automatically, audit record. Bind a second server: `pending_widen` until an admin applies. Add a foreign policy to the key on the Dashboard: preserved and reported.
6. Delete the proxy on the Dashboard: next sync marks `missing`, unpublishes, suspends the key, notifies. Recreate under the same id (PUT with the same `info.id`): resumes. Delete the key on the Dashboard: ledger shows `revoked/deleted_on_dashboard`.
7. Switch the connection to `catalogue`: minting refused (`ErrCapabilityUnavailable`); submit a community MCP server; approve → `pending_platform` row, handoff package, `registration_handoff` webhook delivered to a local receiver; create the proxy on the Dashboard by hand; link it.
8. Segmentation: the local stack has no MDCB, so set `known_gateway_tags=["edge-eu"]` on the connection, register a proxy with that tag, and confirm `gatewayTags {enabled:true, tags:["edge-eu"]}` in the stored definition on the Dashboard and the chip on the portal detail page; the MDCB path is covered by the fake in M1 and by a manual run against a Tyk MDCB stack when one is available.
9. Automated: `go test ./services/tykmcp/... ./api/... -run TykMCP`, `cd enterprise && go test -tags enterprise ./features/tykmcp/...`, Jest for touched components, Playwright `tests/ui/tests/mcp-portal.spec.ts`, live suite behind `TYK_MCP_LIVE_TESTS=1` in the manual comprehensive CI job.

## 17. Resolved questions

1. **Privacy scores are always admin-set.** Imported servers have no score until an administrator assigns one, and `publish` refuses without it. `auto_publish` works only with an administrator-chosen `default_privacy_score` on the connection; there is no platform default. (Decided 2026-09-16.)
2. **The internal `mcp-registry` plugin is for Tyk Technologies' own use only.** It is not a customer feature, needs no deprecation notice, and is not referenced anywhere in customer-facing docs or UI for this integration. (Decided 2026-09-16.)

## 18. Implementation status

| Milestone | State | Notes |
|---|---|---|
| M1 Contract + connection | done | `pkg/netguard` URL policy shared with webhooks; MDCB `/dataplanes` scrape drops `api_key`; audit redaction test per secret column |
| M2 Discovery sync | done | connection lease + heartbeat; masked definition, unmasked hash; missing/resume |
| M3 Portal asset class | done | catalogue source, detail page, App binding with visibility + privacy rule, `mcp_access_grants` on activation and every binding change |
| M4 Bundles + broker | done, one item deferred | insert-first mint, reveal-once (`Cache-Control: no-store`), narrowing applied at once, widening `pending_widen` unless the actor holds `mcp-credentials:execute`, external policy ids preserved and reported, verify-GET revoke with `inactive_only` fallback, rotate, reconciliation, admin ledger + access report (`/admin/mcp-credentials`), portal App page key controls (`POST /common/apps/:id/mcp/credentials`, `…/:cid/{rotate,revoke}`). **Deferred**: the live verification of `per_api` mixing and of the MCP-only policy ACL fields on a 5.13+ Gateway (§8.2, §8.4) has not been run; the minimal policy creator (M5) writes plain `access_rights` until it is. |
| M5 Registration (admin) | done | wizard (remote + REST-to-MCP) with the deployment-target control, `POST /mcp-servers/register?dry_run=1` then create, `POST /mcp-servers/:id/push` with live-hash conflict and generic mask splice (every `***` restored from the live document, refused when it has no counterpart), delete-on-Dashboard for Studio-origin proxies with `?force=true` revoking keys left without access, minimal policy creator (`POST/PATCH /tyk-connections/:id/policies`, partitioned only, tagged `studio-managed`, pin in the same call), source API and operation pickers, `GET /tyk-connections/:id/gateway-tags`. A Studio-registered proxy carries its static upstream token as a global request-header transform; header values whose name looks like a credential are masked like `upstream.authentication`. |
| M6 Community registration | done | submission `resource_type=mcp_server` (payload schema in `services/tykmcp/submission.go`, `upstream_auth_token` encrypted at rest and `[redacted]` in every response), validation against the connection at create/update without a Dashboard call, reviewer test = Dashboard dry run on full-mode connections (skipped, never the submitter's upstream, elsewhere), two-phase approve (`RegisterFromSubmission` first, durable via `submissions.external_resource_id`/`resource_id`, then the approval transaction; a retry adopts a proxy already tied to the submission, imported on the same listen path, or found on the Dashboard by listen path), handoff on catalogue/broker connections (`pending_platform` row, `registration_handoff` event without secrets, admin notification, `GET /mcp-servers/:id/handoff` masked by default and with the credential only for `execute` holders, audited), `POST /mcp-servers/:id/link` merging the pending row onto the imported proxy, portal form section and submission detail, reviewer page with deployment-target override and publish, server page handoff section with candidates. Not automated: delivery of `registration_handoff` through the webhooks E2E harness (the topic is published on the same bus as every other `system.mcp_server.*` event). |
| M7 Docs + polish | done | `docs/site/docs/tyk-mcp-integration.md` (modes with Dashboard permission recipes, MDCB and tags, publishing, bundles and keys, drift, registration, submissions and handoff, access report, permissions, configuration, dev-stack recipe, limitations), sidebar entry, `features/README.md` entry, `CHANGELOG-v2.2.0.md` entry. The `per_api` and MCP ACL field checks were run live on 2026-09-16 (see §8.2 and §8.4); `registration_handoff` delivery through webhooks is covered by `api/tykmcp_webhook_enterprise_test.go`, which also fixed the event envelope: every `system.mcp_server.*` / `system.mcp_credential.*` / `system.tyk_connection.*` event now carries the standard `{object_type, action, object_id, user_id, timestamp, object}` payload. Live §16 run: see §19. |

| Tool discovery in the wizard | done (2026-09-29) | Remote registrations pick the allow-list from the upstream's `tools/list` (§7.2, §10): "allow every tool" vs "only the tools I select", checklist with descriptions, typed names kept and flagged when not offered, list dropped when the URL or credential changes, typed fallback when discovery fails. `pkg/mcpintrospect` lives in core so the enterprise module only gains mcp-go (the version core pins) in its `go.mod`. Not in the portal submission form or the server page's editor. |
| Tools import on connections | done (2026-09-17) | The Tools list's "Import OpenAPI → Tyk Dashboard" path was rebuilt on `tyk_connections` and the enterprise Dashboard client (`GetSourceAPIDocument`, `/tools/import/tyk/*` under `tools:write`, inline quick-connect in the wizard). The pre-existing core `providers/` package (a second, process-global Dashboard driver) and `/api/v1/providers/*` were deleted; CE keeps direct import only. |

Broker rules that were settled during M4 and are not obvious from the code:

- A policy id Studio once wrote onto a key stays Studio-managed after the policy is un-pinned; only ids Studio never wrote count as external. Otherwise an un-pin would strand the old policy on the key forever.
- A server that comes back from `missing` re-runs drift with `forceApply`, so keys suspended for `no_access_policy` are resumed without an approval round-trip: the access was approved before the outage.
- Policy pins are hard-deleted (`Unscoped`) on re-pin; soft-deleted rows would keep the unique index and refuse the re-pin.
- The Dashboard answers a policy create with the new id in `Message` (not `ID`); the client accepts either.
- `Submission.BeforeSave` encrypts the payload map in place, so a struct saved twice would encrypt the ciphertext again; the MCP approval reloads the submission between its two writes, and the enterprise tests copy the payload before seeding.
- GORM `default:true` on `tyk_connections.accept_handoffs` turns an explicit false into true on insert; `CreateConnection` writes the false back after the insert.
- Linking keeps the Dashboard-derived fields of the imported row and moves the Studio-owned ones (owner, description, tags, privacy score, teams, submission) from the pending row; a differing name becomes an override.
- **Dashboard 5.14 ignores `dryRun` on `POST /api/mcps` and `POST /api/apis/oas`** (verified live 2026-09-16: every spelling created a real API, and a persisted "dry run" on the same listen path made the Gateway rename both proxies with a "Listen path collision"). Studio therefore never sends dry runs: previews are rendered and checked locally (`RegisterPreview.dashboard_validated=false`) and the Dashboard validates on create or push. The capability probe posts an empty body instead: a permitted user gets `400 the payload should contain x-tyk-api-gateway` with nothing persisted (recorded as `mcp_write=ok`, since the permission check runs first), a denied user 401/403.
- A sync re-probes the connection; `applyProbe` merges instead of replacing, so an `unverified` probe result never erases a state a real write proved (found live: `policies_write` fell back to unverified after the first policy was created).
- `mcp_servers` unique indexes (`slug`, `connection_id+tyk_api_id`) are partial over live rows (`deleted_at IS NULL`): soft-deleted servers must not block re-registering or re-importing the same proxy. Found live: the second registration of a name failed with `duplicate key value violates unique constraint "idx_mcp_servers_slug"` after the first had been deleted, leaving an orphan proxy on the Dashboard.
- Gateway propagation lags the Dashboard by up to ~10 s: a key update that references a policy created moments earlier fails with `403 Failed to update session object to Tyk` until the gateway has loaded it; the credential records the drift error and the next sync retries.
- OAuth 2.1 proxies built by the wizard carry `components.securitySchemes.oauth21` (`type: oauth2`) plus `protectedResourceMetadata` directly on the vendor scheme; the discovery parser classifies the scheme as `oauth21`; the OAS `flows` object stays empty.

UX round (2026-09-17, after the user's review of the dev stack): the admin pages were rebuilt on the platform primitives (see §9), MCP servers moved from direct team grants to tool-catalogue membership (`PUT /mcp-servers/:id/catalogues`, numeric ids; the team picker had shown ids and the string-id body `{"group_ids":["1"]}` was refused), Settings → "Tyk Dashboard" became "Tyk Connections", Build app is offered only for brokerable servers and binding a non-brokerable one is refused server-side (so the access report is key-backed by construction), and connections gained the API template id (§5) with Studio-side merging verified against Dashboard 5.14 (template merged on `POST /api/apis/oas?templateID=`, ignored on `POST /api/mcps`; the definition wins on conflicts, arrays are replaced).

## 19. Live verification (2026-09-16)

`tests/tykmcp/live_e2e.py` ran the §16 recipe against Tyk Dashboard 5.14 + Gateway EE (local Docker stack) and the enterprise dev Studio: **80 checks passed** covering connection probe and effective mode, registration with dry-run preview, the policy creator, pinning, publishing and team grants, portal catalogue and App binding, approval, key minting (shown once, endpoint and `mcp-remote` snippet), a JSON-RPC `initialize` and `tools/list` through the Gateway with the key (and a 401 without it), the static upstream header arriving at the upstream, the Dashboard key carrying both policies, `meta_data.studio_*` and the `ai-studio` tag, the access report, Dashboard-side limit edits causing no drift, automatic narrowing on re-pin, widening held for approval after a second server was bound and applied by an administrator, a foreign policy preserved and reported, the proxy going missing (server unpublished, key narrowed) and resuming under the same id (key restored without approval), a key deleted on the Dashboard showing as revoked, re-mint and rotate, catalogue mode refusing to mint, a community submission with the credential redacted, approval producing a `pending_platform` server, handoff packages masked and with the credential, the `registration_handoff` webhook delivered to a local receiver without the secret, manual creation from the package, sync, link, and `gatewayTags` on the Dashboard definition, the catalogue row and the portal detail.

Run 7 (2026-09-17, after the UX round): **87 checks passed** with the driver switched from team grants to tool-catalogue membership (`PUT /mcp-servers/:id/catalogues`, string ids refused with 400, the server lists its catalogue by name, portal visibility through Catalogs → Teams) and with an API template: a `oas-template` asset created on the Dashboard, `template_id` saved on the connection and probed as `template_read=ok`, the registered proxy carrying the template's `trafficLogs` and `contextVariables` defaults while the registration's upstream URL won, and the preview naming the template.

What the run found and fixed (M8): Dashboard 5.14 persists dry runs (previews are now local; the probe writes nothing), the sync's re-probe reset learned capabilities (merge), soft-deleted servers blocked re-registration (partial unique indexes), connection deletes left servers and policies behind (cascade), an upstream URL pasted with its `/mcp` endpoint was proxied to `/mcp/mcp` (suffix removed with a warning), and `per_api`/MCP ACL field behaviour (§8.2, §8.4). Known Tyk timing: the Gateway loads a new proxy or policy within about ten seconds of the Dashboard change; a key update that references a policy created moments earlier fails until then and is retried on the next sync.


## 20. Tyk 5.17 identity settings and governance (TAS-125)

User documentation: `docs/site/docs/tyk-mcp-integration.md`. An agent is an App, so it has its own key per connection with the alias `app:<app id>`; there is no separate agent id in the key's metadata. This section overrides the older sections where they differ.

**Capabilities.** `token_exchange_actor`, `mcp_aggregator`, `remote_tool_overrides`, `mcp_2026_07_28` (`models.TykMCP517Capabilities`), in the connection's capabilities JSON. A Dashboard is judged by markers in `GET /api/schemas/apidefs/mcp`; there is none for 2026-07-28, so the aggregator marker stands for it. A known gateway node or MDCB data plane older than 5.17 turns them to `no`; an unknown version to `unverified`. The UI offers a setting only for `ok` (`tykSupports`), and the service refuses it otherwise (`ErrCapabilityUnavailable`). `info.version` of proxies and aggregators is `2026-07-28` when supported, else `2025-11-25`.

**Upstream identity** (schema 68, `mcp_servers.upstream_identity`). `models.MCPUpstreamIdentity`: `none`, `static_header` or `token_exchange`, parsed from the definition on sync and free of secrets. `RegisterInput.upstream_identity` renders it.
- Token exchange goes on the proxy's `oauth21` scheme (`tokenExchange.providers[]`), so it needs OAuth 2.1 consumer authentication and a remote server.
- **Upstream audience** (`upstream_audience.go`). Tyk runs the JWT scheme once per stage of a JSON-RPC call, and after the first one it sees the exchanged token. `jwtAuth.allowedAudiences` therefore holds the proxy's own audience first, then the upstream's. An administrator accepts them by name, at registration and in a push that turns the exchange on or adds an audience. Only the server works out the list, from the finished definition (template, overrides, merge): a dry run returns it as `upstream_audiences` (a push: those the live proxy does not accept yet), and the write needs exactly these names in `accepted_upstream_audiences` (`checkAcceptedNames`), or it is refused with the list. Administrators only: anyone else who sends names gets 403, in a dry run too (`mayAcceptUpstreamAudiences`); `mcp-servers:execute` is not enough. A push without names keeps what the proxy accepts and is refused if the exchange then needs another audience; if the push does not change the exchange, it goes through and warns about an audience that is not accepted. An audience that the live proxy's exchange asks for and the pushed one no longer does is taken out without a choice (`setUpstreamAudiences`); one left over from an edit at Tyk stays, because the live exchange no longer names it. Two limits: a client with a token for the upstream can call the server, and analytics do not name the calling agent, nor are its calls booked to an App. Refused: a provider without an audience (with the `jwt-bearer` grant too), an audience that is a URL that is not valid or has a credential or a fragment in it, the server's own audience or endpoint, and an audience another MCP server uses, in either order (`checkedAudiences`, `checkOwnAudience`; all connections and Workspaces). Names are refused for a proxy whose token validation is not Studio's (`managesTokenValidation`). A submission has no way to accept audiences, so its check and its approval refuse a template that turns the exchange on, for every sign-in method (`ErrSubmissionExchangesTokens`). The preview of a new server without OAuth 2.1 only lists the audiences (`templateExchangeNote`). The choice is stored only in `allowedAudiences`. A provider also has to name the issuer of the client's token, or Tyk refuses the call: a new proxy's only provider without issuers gets those of the authorization servers (`setExchangeIssuers`), and `exchangeIssuerNote` warns about the rest.
- A sync does not change the audiences. It reports a server that does not accept its upstream's audience or shares it (`exchangeProblem`), and one that still accepts it after an edit on the Dashboard turned the exchange off or changed its audience (`reportLeftoverAudience`, audited). The server's details carry `upstream_warnings` (`upstreamWarnings`; not in lists): audiences accepted, audiences refused, and an exchange that does not cover every call. With a second JWT scheme added by hand at Tyk they can be wrong or missing; no write goes by them.
- Grants: `token-exchange` (RFC 8693) and `jwt-bearer` (RFC 7523 at the identity provider; not Tyk's upstream jwtBearer). Client authentication: `client_secret_basic`, `client_secret_post`, `private_key_jwt` (`certId`).
- An actor token (source `client_credentials`, `header` or `static`; `requireMayAct`) turns impersonation into delegation. Tyk supports it with the `token-exchange` grant only.
- `tool_overrides` become `x-tyk-mcp-server` primitives with `source.toolName`. They carry no `allow`: Tyk 5.17 refuses it on remote proxies.

**OAuth 2.1 token validation.** `X-Tyk-OAuth2` publishes metadata and runs the exchange but does not validate the token, so AI Studio requires a JWT scheme (`jwtAuth`) with it.
- Issuer, `jwks_uri` and algorithm family come from the authorization server's metadata, fetched under the URL policy. Refused: another issuer, no `jwks_uri`, HMAC keys, more than one family.
- The audience is `token_audience`, else the first one the JWT scheme already allows, else the endpoint URL (`tokenAudience`). It is written to `jwtAuth.allowedAudiences` only.
- The protected resource (`resource`) is the endpoint URL, never the token audience: clients ignore metadata whose `resource` is not the URL they called (`publishEndpoint`). It is filled in where the definition names none, and follows a push that changes the listen path or custom domain. An allowed audience that is exactly the old endpoint URL follows as well (`moveAudience`), every other one stays; the push is refused if another server uses the new URL (`audienceUser`), the server's own exchange targets it, or the endpoint URL is the audience and the new host is neither the present one nor in the connection's gateway URLs (`movedEndpoint`, `ownHost`). A resource that an administrator set stays, but that alone does not make Tyk accept tokens for it.
- `defaultPolicies` holds `jwt_policy_id` (administrators only; never edited by AI Studio) or a policy AI Studio owns: tag `ai-studio-jwt`, `meta_data.studio_connection_id` and `studio_jwt_api_id`. Only a policy with all three marks is reused or deleted.
- A push cannot change the OAuth 2.1 schemes (token exchange aside) or the security requirements (`checkPushedTokenValidation`); the live JWT scheme is written back.
- `MCPAuthDetails.token_validation` is derived from the live definition.
- Dashboard connections only.

**Syncs that write.** On a full-mode Dashboard connection, a sync repairs proxies of origin `studio` or `submission`: missing `stripAuthorizationData` on key proxies (`restoreClientKeyStrip`) and missing token validation on OAuth 2.1 proxies (`restoreTokenValidation`), with the client token rule in the same write. If a proxy without token validation has a header setting that rules the rule out, the sync writes neither the validation nor the rule. It also sets the client token rule on proxies that lack it (`restoreTokenRule`). Proxies of origin `dashboard` are never written. All are audited; a failure is recorded on the sync run. On a full-mode Gateway connection, `repairDesiredDefinitions` sets a missing `stripAuthorizationData` in the stored definition, and the client token rule if the stored definition uses OAuth 2.1, and the same sync writes it to the nodes (audited).

**Client token on OAuth 2.1 proxies** (`client_token.go`). `withholdClientToken` adds the global request header `Connection: Authorization` to remote OAuth 2.1 proxies, except where Tyk exchanges the token on every call, at registration, on every push, in the handoff package and when a sync adds the token validation. Tyk checks the token once per stage of a JSON-RPC call, so `stripAuthorizationData` or a removed header fails the next check; hop-by-hop headers are dropped only when the request leaves the gateway. Every call is exchanged (`exchangesEveryCall`) if each provider has a default audience or the `jwt-bearer` grant, the scheme and the exchange are enabled, and no path or tool has `ignoreAuthentication`. This has to hold for every scheme Tyk may take for OAuth 2.1 (`exchangeSchemes`): each vendor block with a `scopeCheck`, `protectedResourceMetadata` or `tokenExchange` key, enabled or not, unless Tyk makes another kind of scheme of it (API key, HTTP basic or bearer). In doubt the rule stays, and administrators read why. The open-source Gateway ignores token exchange, so the rule always applies there. A REST API exposed as an MCP server gets no rule: Tyk sends no client token there. The file comment lists what to check with a new Tyk version. `checkUpstreamHeaders` refuses a different `Connection` header or its removal (where every call is exchanged, any `Connection` header that is added or removed), an added or removed `Authorization` header, and a header that copies the token (`$tyk_context.headers_Authorization`), globally, per operation, tool, resource and prompt. To send the upstream the client's token as well, an administrator sets another `Connection` header on the Dashboard; pushes of that definition are then refused.

**The rule on existing proxies** (`token_rule_sync.go`). `restoreTokenRule` writes only if the live definition has the hash of the listed one, at most 50 per Dashboard connection and sync (the rest is counted in the sync run's error; `restoreTokenValidation`, which sets the rule in the same write, counts toward the 50 but is not held back). It takes out `stripAuthorizationData` only when the rule is in effect, and takes out the rule itself where every call is exchanged (`setExchangeRule`, with `stripAuthorizationData` unless another sign-in method is in use). With the exchange on, Tyk refuses anything in `Authorization` that is not a JWT, whatever method signed the caller in, so the rule is not needed there; `stripAuthorizationData` stays for a credential in a header of its own. A push does the same (`withholdClientToken`). `setTokenRule` gives the reason for a proxy that is left alone: a token taken from another place, own `Connection` or `Authorization` headers, a switched-off transform with entries, another sign-in method, or a field in two spellings. One that exchanges the token on every call is named only if something is wrong with its audiences (`exchangeProblem`). Administrators get one notification for the servers changed and one for those left alone, the second once per list; each names at most 20. "Once per list" (`notifyList`) means once for as long as a list stays the same: a sync that finds it empty or changed renames the ID of the earlier notification, so the same list notifies again when it comes back. A sync that stopped early, missed a Gateway node or could not read something renames nothing. A list first told while a node was down (ID with `:partial`) notifies again only after a sync has found it empty. Every change is audited. The run keeps the list of changed servers in `error` until it ends, and the next sync reports it if the process stopped (`reportStoppedSyncs`). Two more notifications, also once per list, name the servers whose token exchange does not cover every call (`exchangeIdle`) and those where `stripAuthorizationData` stays on because of another sign-in method, with or without the rule, so that Tyk refuses OAuth 2.1 calls (`callsRefused`). On a Gateway connection there is no limit, and the notification goes out after the nodes were written. On a connection that is not in full mode, nothing is written: `reportWithoutWrite` names the servers to check and the credential to look for, the client's Tyk key, OAuth 2.1 token or both (Dashboard and Gateway). It also names servers whose calls Tyk refuses, and those that exchange every call but have the rule, which keeps the exchanged token from the upstream.

**Pushes are read-modify-write.** The merge-patch from the definition last loaded to the edited one is applied to the live document. The live-hash conflict check still refuses a push over a changed proxy. `gateway_overrides` is a merge-patch of `x-tyk-api-gateway` at registration, limited to what the wizard does not own. `stripAuthorizationData` cannot be changed there (`checkKeyStripOverride`).

**Masking.** Every `transformRequestHeaders.add` value is masked, whatever the header's name (except the client token rule `Connection: Authorization`), and restored by header name on push. The protected resource and the ID extractor's `source` are shown; a URL with a credential in it is masked. A setting under `server.authentication` that `knownAuthPaths` does not list is masked by its name (`secretAuthKey`), so `tokenExchange.providers[].customParams.requested_token_use` is masked because its name contains `token`. A name that occurs twice is refused. Rows stored before the change are masked by the next sync. List entries are restored by identity, never by position (`spliceMaskedList`): the name and every endpoint, or endpoints and client ID for an entry without a name. An entry with a masked value that has no single match, or a setting in two spellings, is refused. An endpoint may come or go with its whole block (delegation on or off).

**Aggregators** (schema 74, `mcp_aggregators`: one per App and connection). The proxy has the upstream `tyk://mcp-aggregator` and the listen path `/app-<id>-mcp/`, and is not catalogued by sync.
- Members are the App's keyable servers on the connection (more than 50 is refused), with the key's tool allow-lists. An unreadable policy is an error, never "every tool".
- The key gets it through a Studio-managed ACL policy (Dashboard) or inline rights (Gateway).
- Tyk calls a member at its bare listen path, and Studio registers a remote server with the endpoint `/mcp` below it (`upstreamBase`). `aggregator_form.go` therefore moves `/mcp` into the proxy's listen path and upstream URL before a server joins (`toMemberForm`): only a proxy Studio registered or one linked to a submission, only while it is what Studio last read, and only if every setting is in the positive list `formSettings`, so that direct calls reach the same address under the same rules. `changeMembers` does it under the connection's sync lease, after reading the Dashboard's policies again for path rules (`rulesNow`). It is not undone. Path rules on keys made outside Studio are not checked.
- The change affects every App with the server, so it takes `mcp-servers:execute` in the server's Workspace: either `POST /mcp-servers/:id/prepare-aggregator` (**Prepare for aggregators**, `PrepareForAggregators`) or a save by someone who has it (`SetAppAggregatorAs`, `mayChange` per Workspace). Other saves leave the server out with `leftOutForm` and record it with the tool list `[""]`. No sync changes a proxy. A prepared server joins the aggregators that recorded it: `checkWaitingApps` evaluates their keys, for up to five minutes and 20 seconds of it within the request, and the next sync does the rest. With no server ready, the save is refused. The audit entry names the person (`recordAuditAs`). On a Gateway connection the change is stored before the nodes get it, and `reconcileGatewayNodes` delivers it to nodes that missed it.
- Other additions wait for the next save. Removals are pushed before the key is granted the aggregator; if that fails, the key does not get it.
- What a sync corrects, because it evaluates every live key: the members' tools, both ways, members the key no longer reaches, and the aggregator's limits and tool rules (its policy on a Dashboard, the key's entry on a Gateway), also when they were changed on the Tyk side or saved by an earlier build. The aggregator's definition and policy are Studio's own, so they are compared as a whole with what Studio wrote (`verifyDefinition`), one read per aggregator; the connection's template is read at most once a minute.
- What a sync does not do: create a deleted aggregator proxy again (the key loses the aggregator until the next save), or add new servers.
- A member's definition, its policies and the key's settings are written by others. `aggregator_leftout.go` lists the fields Studio understands (Tyk 5.17.0, `testdata/tyk-5.17-fields.txt`); any other field or value leaves the server out, with the reason. `mayComeBack` tells which reasons end by themselves with a sync.
- Tyk applies nothing of the members' consumer policies to a call through an aggregator (its hop into a member runs with a fresh session), so `aggregator_access.go` states them on the aggregator: the strictest rate limit and quota (`strictestLimit`, a partial order) and the tool rules as `<alias>__(?:rule)`. On a Dashboard this is the aggregator's policy, on a Gateway the key's entry, whose fingerprint includes the limit. The policy states every allow-list: `upstreams[].tools` takes names only, and is pushed after the policy.
- The rules come from every policy on the key (`desiredSet.onKey`), also from outside Studio (`external_policy_ids`), merged like Tyk's `mergeACLRules`, with the strictest limit. Tyk applies a plan to the whole key. `rulesOf` therefore counts every policy on the key for a server, also other servers' plans (`tighterLimit`), unless a policy that names the server's API sets the rate or quota, a limits-only one (§8.3) included. A policy Studio never cached, cannot parse, or that is `per_api` leaves every server out.
- Tyk skips a member's own authentication on a call from an aggregator. `authLeftOut` therefore takes only servers whose definition has exactly one enabled scheme, a token or basic, and no client certificate or signature.
- On a Gateway, blocked tools or per-tool limits added by hand to a server's entry are not noticed: Studio owns the entry and overwrites it at its next write.
- **Order** (`evaluateOnce`): the aggregator is planned from what the key has in Tyk. If the key changes, the aggregator is first narrowed to what the key has and what it gets both allow (`narrowMembers`, `tighterLimit`), then the key is written, and a second pass sets the aggregator to exactly what the key allows. Only an active key widens it, and only if no other usable key of the App has other entitlements. Every save evaluates the key first and is refused if an active key cannot be written.
- **Two runs at once** (`evaluatePasses`): a run that writes the aggregator saves the credential before its first write to Tyk and after its last. A lock version changed meanwhile makes it read key, definition and policy from Tyk and start again. There is no lock: while runs overlap, the aggregator can briefly allow more than the key.
- The aggregator is switched off before the key loses it: no member left, a plan that fails, no recorded members, or a Gateway limit that cannot be worked out. The members stay recorded with the tool list `[""]`, so they are back once the key has them.
- A policy that is gone from Tyk reaches nothing (`policyReach`), so its replacement waits for an administrator. A key with nothing else is switched off meanwhile.
- **Policy edits** (`UpdatePolicy`): the request waits up to 30 s for the check of the keys that have the policy; the check goes on in the background for up to 5 minutes, and the answer carries `notice`. Keys there was no time for are marked for the next sync, which checks every live key anyway.
- A member with no tool in common with the old key keeps its place with the tool list `[""]` and is left out of the live definition until the key has changed. If that is every member, the aggregator is switched off meanwhile.
- An owner's save leaves out a server that waits for approval (`limitToKey`), and its policies do not count for other servers either. The aggregator is on a key only if the key has every server in it.
- When an allow-list changes, names stay if the other list's pattern matches them. A name with a dot is a pattern to Tyk. Two different patterns are not intersected: the server has no tool until the key has changed.
- The stated shared limit is read from what the key has, never from what it should have.
- On a policy update, the Dashboard stores `access_rights_array` over `access_rights` when both are sent. `writeTo` drops the list.
- One allowance per aggregator, apart from direct calls: Tyk sets `allowance_scope` per API.
- A member whose limits or rules cannot be stated is left out, with the reason in `left_out`.
- A failed write is tried again at every sync. If the aggregator could not be written, it is read back: the key keeps it if it allows no more than the key (`aggregatorIsWithin`), with the reason in the credential's `last_error`, and loses it otherwise. Then its definition is switched off first, which needs neither the template nor a key write; if that fails, too, the error stays and every sync tries again. `aggregatorKeyWarnings` puts a message in the aggregator's `warnings` on the App page; a failed key write also has its reason in `last_error`.
- TT-20027: no forwarding of the caller's identity and no token exchange behind it.

**Governance mode.** `models.MCPGovernanceMode` is the only place the rule is written: `external` if any scheme is, else `idp`, else `studio`; an unknown scheme, or none, is `external`. `governance` is on the admin server response, the App's `mcp_servers`, the portal catalog item and the App MCP summary. The UI warns for any mode that is not `studio`, a missing one included.
