# Token Authentication (Enterprise)

Microgateways accept OAuth2 client-credentials access tokens (JWTs) issued by an external identity provider (Entra ID, Okta, Auth0, Keycloak and others) in place of, or alongside, App keys. Each token is mapped to an AI Studio App by its client, and the App's grants decide what the token may reach, exactly as for an App key. This replaces the OAuth2 Client Credentials plugin (`com.tyk.enterprise.oauth2-client-credentials` 1.3.x), which is deprecated.

Jira: TAS-51. User docs: `docs/site/docs/token-authentication.md` and the migration guide `docs/site/docs/token-authentication-migration.md`.

- **Edition:** Enterprise build, any Enterprise license (no entitlement of its own). In the Community Edition every token auth route answers 402 (`authz.EnterpriseRequired`).
- **Where it runs:** hub-managed Microgateways only. Studio's embedded gateway does not run token auth: an endpoint with token auth on answers 503 there (logged), and is never served with App keys.
- **Naming:** "Identity providers" is the SSO page (`SSOSupport.md`). This feature is **Token authentication**, and its providers are **token issuers**. UI: Settings > Token authentication. Go packages: `tokenauth`.

## Decisions

1. Microgateway only; the embedded gateway refuses token-auth endpoints (503).
2. No upgrade import from plugin 1.3.x and no plugin 1.4.0 release. The plugin is deprecated by docs and changelog, with a migration guide. When native token auth and the plugin are both attached to an endpoint, native auth runs first and decides.
3. No LLM-specific settings beyond attachment. A token maps to an App, and the App's grants decide what it may reach. An endpoint only turns token auth on, chooses its accepted issuers, and chooses whether App keys are still accepted. No per-endpoint audience, scopes or claims.
4. Client bindings and approvals live in the App views (Create, Edit, Detail); cross-cutting settings live in Settings.
5. Issuers have request headers (sent with discovery and JWKS fetches, for example `Authorization` for a private JWKS endpoint), held encrypted or as secret references. URL fields accept `$SECRET/` references too. No token-introspection client secret.
6. Owner disable raises `credential.changed` for each owned App credential, which also fixes the delay for API keys.
7. Tools, datasources, model routers, semantic routers and plugin custom endpoints get token auth too.

**Token scopes are not enforced.** A bound client's token gives the access of its App (narrowed to the user's entitlements when an agent acts for a user, below), whatever `scope`, `scp` or `roles` it carries. The permissions claim is only used to choose templates during auto-provisioning. To narrow what a client can reach, narrow its App.

## Data model (core `models/token_auth.go`)

Schema version 54 added the tables (additive).

- **TokenIssuer** (`token_issuers`): `name`, `slug` (unique), `issuer_url`, `jwks_uri` (optional; discovered from `<issuer>/.well-known/openid-configuration` when empty), `audience` (required unless `allow_any_audience`), `allow_any_audience` (schema version 63; issuers stored without an audience get it at start, `BackfillTokenIssuerAudienceWaiver`), `tenant_claim` (default `tid`), `client_id_claim` (default `azp`), `subject_claim` (default `sub`), `permissions_claim` (default `permissions`; Entra ID uses `roles`), `adapter` (`generic` or `entra`; default `generic`), `subject_mode` (`auto`, `always` or `never`; default `auto`), `jit_provisioning` (default off), `email_claim`, `name_claim`, `groups_claim`, `group_mapping` and `default_group_id` (User resolution, below), `additional_claims` (name to exact value; dot paths allowed), `request_headers` (name to value; every value is a credential), `ca_bundle` (PEM, optional), `enabled`.
  - **Validation:** name and issuer URL required; issuer URL and JWKS URI must be https (after secret resolution); claim names non-empty; header names valid tokens.
  - **Secrets:** the issuer URL and JWKS URI accept `$SECRET/` references (resolved with `secrets.ForEdge`). Header values are literals encrypted at rest or `$SECRET/` references (`secrets.ForEdgeCredential`). The API returns `[redacted]` for stored literals and keeps the stored value when `[redacted]` comes back. Writing a reference needs `secrets:read`. An `AfterSave` hook records secret references, so a referenced secret cannot be deleted or moved while in use.
  - **Delete:** refused (409) while bindings or endpoints use the issuer, listing them.
  - **Status:** `GET /token-auth/issuers[/:id]` returns `status.used_by` (Apps and endpoints using it) and `status.problem` (why edges cannot use it: an unresolvable secret reference, an undecryptable header).
- **TokenAuthSettings** (one row): `jwks_cache_ttl_seconds` (default 3600, 60 to 86400), `jwks_max_stale_seconds` (default 86400, at least 60), `token_leeway_seconds` (default 30, 0 to 300), `auto_provision_enabled`, `require_approval`, `system_user_id`, `provision_timeout_seconds` (default 10, 3 to 30). Turning auto-provisioning on without a system user and at least one mapping is refused (the plugin silently switched it off).
- **TokenAuthTemplateMapping:** `permission_tag` (unique), `template_app_id`, `description`, `require_approval` (null = the settings default). Deleting a template App that a mapping uses is refused with 409 naming the mappings (`services.AppIsTemplateError`, on the admin and portal App delete routes). Removing the last mapping while auto-provisioning is on is refused (400).
- **AppTokenBinding:** `app_id` (unique: an App has at most one binding), `issuer_id`, `tenant_id`, `client_id` (unique together: a client belongs to one App, enforced by the database), `approval_status` (`approved` or `pending`), `provisioned_permissions`, `provisioned_template_ids`, `auto_provisioned`. Deleted with its App. Tenant and client are required. A new binding is approved; changing one keeps its approval status; changing its issuer, tenant or client clears the provisioned fields.
- **EndpointTokenAuth** (primary key `object_type`, `object_id`): `object_type` is `llm`, `tool`, `datasource`, `model_router`, `semantic_router` or `plugin`; `enabled`; `issuer_ids` (empty = every enabled issuer); `allow_app_keys` (default false: App keys are refused, as on an endpoint with auth plugins). Deleted with its object.

## Studio API (core handlers, Enterprise service)

- **Admin** (`authz.FullAdmin`): CRUD `/token-auth/issuers`, `POST /token-auth/issuers/:id/test` (discovery and JWKS fetch as an edge would; reports the key count and errors), `GET/PUT /token-auth/settings`, CRUD `/token-auth/template-mappings`.
- **Issuer names for editors:** `GET /token-auth/issuer-options` returns id, name, slug and enabled only, to callers who hold write on llms, tools, datasources, model-routers, semantic-routers, plugins or apps, globally or in any Workspace (403 otherwise).
- **Per endpoint:** `GET/PUT /llms/:id/token-auth` and the same for `tools`, `datasources`, `model-routers`, `semantic-routers` and `plugins`. Workspace-scoped, read and write gated by that object type's permission. The GET also names the accepted issuers (id, name, slug, enabled).
- **Per App:** `GET/PUT/DELETE /apps/:id/token-binding` (apps read or write in the App's Workspace). `POST /apps/:id/token-binding/approve` needs `apps:publish` and `POST /apps/:id/token-binding/reject` needs `apps:delete`, as activating and deleting an App do; both check the object and answer 409 when the App is not awaiting approval. A binding to a client that another App holds answers 409, naming that App (and carrying `meta.app_id`) only when the caller can read it; otherwise it says "another App". The binding GET names its issuer.
- **Apps list:** `GET /apps?token_approval=pending` lists only Apps whose binding is pending (any other value is 400), and each App with a binding carries `token_client {approval_status, auto_provisioned}`.
- **Registration:** the Enterprise service registers through a core hook (factory, as `services/sso/factory.go`); public packages never import enterprise. The API answers 402 when the service is not linked in (`tokenauth.IsEnterpriseAvailable`). The UI gates on the edition from `/common/system`; the nav item is added with `when(in.enterprise, ...)` in `api/nav.go`.
- **Events:** `system.token_auth.changed` (issuers, settings, mappings, endpoint attachments; payload `what`, `object_id`) triggers snapshot recompute. `system.token_bindings.changed` (object id the App) triggers binding table recompute, and is carried by the cluster relay.

## Hub to edge

- **Snapshot** (`ConfigurationSnapshot`): token issuers (secrets resolved at the hub; header values encrypted for the Microgateway; an unresolvable credential is sent as refused and that issuer is unusable on the edge, logged), token auth settings, and endpoint token auth per object. These are in the config checksum, so a change marks edges pending.
- **Binding table:** not in the checksum (like Apps). Studio computes `(issuer, tenant, client) -> app_id`, live only when the binding is approved, the App is active, its credential is active and its owner is enabled. It is per edge namespace (bindings of global Apps and of the namespace's Apps), with a SHA-256 hash over the sorted entries.
  - **Transport:** on the `SubscribeToChanges` stream: `ControlMessage.token_bindings` (full, or a delta of upserts and removed keys with `base_hash` and `hash`) and `EdgeMessage.token_binding_request`; `HeartbeatResponse.token_binding_hash` announces the hub's hash. The hub sends the full table when the stream opens and on request, keeps the last table sent to each edge and sends a delta on change. An edge applies a delta only when its hash equals `base_hash`; otherwise, or when its hash differs from the heartbeat's, it asks for the full table. A push skipped while an edge's previous push is in flight is sent once that one ends. Only the edge's current stream is pushed to.
  - **Recompute:** on `system.app.*`, `credential.changed`, user disable and enable, binding changes and issuer changes (`system.token_auth.changed`); debounced (about 1 s). Each replica pushes to the edges it holds.
  - **Edge storage:** the edge stores the last table in its database (`token_bindings`), so a revoked binding stays revoked from the first request after a restart.
- **SPIFFE bindings** (`TokenBindingTable.spiffe_bindings`): which SPIFFE ID authenticates as which agent App. A JWT-SVID is accepted only while its SPIFFE ID is on this list with the agent App it is bound to; the snapshot alone may be as old as the last configuration push.
  - **Live** by the same rule as the binding table, for agent Apps only, and while the SPIFFE ID's trust domain is enabled. Deleting or switching off the agent or its credential, disabling its owner, removing or moving the binding, and disabling or deleting the trust domain all reach the edges within about 1 s, without a configuration push.
  - **Transport:** part of the token binding messages. Every full table carries the list, also an empty one; a delta carries it when it changed. The edge takes it only from a message whose table it accepted. `HeartbeatResponse.spiffe_bindings_hash` announces its hash; an edge that holds another list asks for the full table.
  - **No list, no access:** an edge that was sent no list refuses every JWT-SVID (`invalid_token`). There is no fallback to the snapshot.
  - **Edge storage:** stored with the agent lists, so an edge restarted without its control plane goes by the last list. While the stored list or the stored agent lists cannot be read, a JWT-SVID gets a retryable 503 until the hub sends them.
- **First start:** an edge whose configuration has token issuers or SPIFFE trust domains waits up to `EDGE_SYNC_TIMEOUT` (default 10 s) for the hub's full table. If the wait expires it serves its stored table: with none stored it fails closed (`unknown_client`); a stale stored table lasts until the first heartbeat hash mismatch (at most 30 s). The wait ends at once on Stop.
- **Compatibility:** an older Microgateway ignores all of this (and logs "Unknown control message type received" for the table); it keeps accepting App keys on token-only endpoints, so every edge must be upgraded before token auth is turned on. A newer Microgateway against an older Studio gets no token auth data and never asks for the table.

## Edge validation (Enterprise `features/tokenauth`, registered through a core hook)

- **Credential:** the `Authorization` bearer token only. Enabled issuers accepted by the endpoint whose normalised issuer URL matches `iss` are tried (several may share an issuer; the audience tells them apart). Discovery and JWKS fetches refuse a redirect to another host.
- **Signature:** against the JWKS key named by `kid` (a token without `kid` matches only a one-key set). RS256/384/512, PS256/384/512 and ES256/384/512 (P-256, P-384, P-521). HS* and `none` refused; the key type must match the algorithm family and curve. In a FIPS build (`fips140.Enabled()`) RSA keys under 2048 bits are refused. Standard library crypto only (`scripts/fips-guard.sh`).
- **Claims:** `exp` required; `nbf` checked when present; leeway from settings; audience when configured (an issuer has one unless `allow_any_audience` is set); additional claims exact match. Claim names are looked up as a full top-level key first, then as a dot path, so URI-namespaced claims (Auth0's `https://example.com/roles`) work. The tenant and client claims must be present and non-empty (`claim_mismatch` otherwise). The permissions claim may be a JSON array or a space-delimited string.
- **JWKS cache:** cache time from settings. An unknown `kid` or an expired cache triggers a refetch, at most once every 5 minutes per URI. When a fetch fails, cached keys stay usable until the cache time plus the maximum stale time, each use logged as a warning. After that, and while no keys were ever fetched, a token cannot be checked: `services.ErrCredentialCheckUnavailable`, a retryable 503 `credential_check_unavailable`, with the reason `jwks_unavailable` on the span and in the metric. While there are no usable keys (never fetched, or past that limit), a failed fetch is retried after 5 seconds, doubling up to 5 minutes; one request fetches and the others are refused at once. Requests that find the keys too old before any fetch has failed share one fetch and wait for it. A trust domain's bundle works the same way. Discovery is retried on the refresh schedule.
- **X.509-SVIDs** (TAS-123, contract R10): the client certificate of an mTLS connection (`SPIFFE_X509_ENABLED`), or of a load balancer's header (`SPIFFE_X509_HEADER`, read only from `SPIFFE_X509_TRUSTED_PROXIES`, at most 10 certificates and 64 KiB). It is checked on every request, against the `x509-svid` CAs of the trust domain's bundle, and follows the rules of a JWT-SVID. The hook decides between it and other credentials (`newTokenAuthHook`): an App key decides alone where the endpoint accepts App keys; with a token, both must authenticate, and the certificate's agent acts for the token's user or the token is that agent's own (`AuthenticateCertificateAndToken`, reason `agent_mismatch` otherwise). User documentation: `docs/site/docs/workload-identity.md`.
- **HTTP:** 10 s timeout, 1 MB body limit, https only, at most 3 redirects. Request headers and the CA bundle are applied. Request headers go only to the issuer URL's origin (discovery, and a discovered `jwks_uri` there), to a configured JWKS URI, and through redirects that stay on the same host. A discovered `jwks_uri` on another origin is fetched without them, with a warning naming its host. Internal addresses follow `ALLOW_INTERNAL_NETWORK_ACCESS`.
- **Identity:** App from the binding table, or the user's member App (User resolution); the identity context comes from the issuer's adapter (Identity adapters); auth method `token`. Post-auth plugins see `token_issuer`, `token_client_id` and `token_tenant_id` claims.
- **Reason codes** (structured log field `reason`, one per refusal): `missing_credential`, `malformed_token`, `unknown_issuer`, `bad_signature`, `unknown_key`, `wrong_audience`, `expired`, `not_yet_valid`, `claim_mismatch`, `jwks_unavailable`, `issuer_unusable`, `unknown_client`, `pending_approval`, `app_inactive`, `agent_unproven` (below), `agent_tenant_mismatch` ([AgentIdentity.md](AgentIdentity.md)); for SVIDs also `untrusted_trust_domain`, `unbound_spiffe_id`, `agent_mismatch`. The client gets a 401 with no detail for these, and a 503 for `jwks_unavailable`. A valid token refused for its identity or project gets that refusal's own status and code (`subject_not_provisioned`, `project_not_allowed` and so on). The token and header values are never logged.

## Identity adapters (Enterprise `features/tokenauth/identity.go`)

An issuer's adapter turns the claims of a validated token into the identity context. `may_act` is never read.

- **`act` present, either adapter:** delegated. The subject is `(iss, sub)`, the actor `(act.iss or iss, act.sub)`, both verified; nested `act` entries are prior actors, most recent first. An `act` without `sub`, or one that is not an object, refuses the token (`invalid_token`).
- **`generic`, no `act`:** the subject mode decides whether `sub` is a person. `auto`: when it differs from the client ID claim, `client_id` and `azp`, and the token is not a service token of Keycloak, Auth0 or Entra (`serviceToken`). That needs every claim the provider signs into such a token, read from the raw claims whatever the issuer maps; a missing or contradicting one means a person. The claims and values are listed in [Token Authentication](../docs/site/docs/token-authentication.md#service-tokens-that-automatic-recognizes). A token without the subject claim names no person, in every mode. The vectors are in `pkg/authidentity/identityvectors/vectors/service-tokens.json`. With a person there is no actor; without one the actor is the client.
- **`entra`, no `act`:** the first match applies.
  1. `xms_sub_fct` has 13 (an agent user): no subject; the actor is `azp`, with the agent user's `oid` for logging.
  2. `scp`, and `xms_act_fct` has 11: the subject is `oid`, the actor `azp`.
  3. `idtyp` is `app`, or `roles` without `scp`: no subject; the actor is `azp`.
  4. `scp` only: the subject is `oid`; no actor.
  5. Anything else, or a missing `oid` or `azp`: no subject; the actor is the client.

  `azp` is read as `appid` when absent (v1 tokens). Facets are tested by code, never by presence.

  **Claims of an agent:** Entra puts the facet claims into a token only when the API's app registration lists them as optional claims. For a token with a subject, the validator says in `Result.UnprovenAgent` which of `xms_act_fct` and `xms_sub_fct` are missing, or that `xms_act_fct` names no agent identity. The edge and the hub refuse such a token (`agent_unproven`) when the client is bound as an `entra_agent`. The refusal is in the audit trail ([AuditTrail.md](AuditTrail.md)). Until the control plane has first sent an edge its agents, the edge answers such a token with 503 (`credential_check_unavailable`), unless it already knows the client as an agent. Until then, a token with a verified actor gets the same 503, unless the edge knows the actor as an agent or as the client of an ordinary App.

## User resolution (`services/token_user.go`, `microgateway/internal/services/token_users.go`)

A verified subject is the Studio user linked to it in `user_external_identities`, by issuer and subject ID. An asserted subject (the on-behalf-of hint, [AgentIdentity.md](AgentIdentity.md)), or one that equals the client ID, is never a user, and the email never finds one.

- **What a token gets:** a client bound to an agent App acts for the linked user, narrowed to that user's entitlements. A client bound to another App gets that App. An unbound client whose linked user has a project member App, and whose token has no agent as its verified actor (else it runs as that agent, for the user), acts as the user, resolved like a personal key (`X-Tyk-Project`, else the default project) and, unlike one, narrowed to that user's entitlements ([AgentIdentity.md](AgentIdentity.md)). Any other unbound client goes to auto-provisioning, and is refused with `subject_not_provisioned` when it names a verified subject and gets no App.
- **Acting as the user** needs personal keys on and a trusted credential list (`EDGE_CREDENTIAL_SYNC=full`): 403 `user_tokens_unavailable` without the list, 503 `credential_check_unavailable` when it is stale or has not synced.
- **Just-in-time provisioning:** the edge sends the token to the hub on the control stream, never on the event bus, at most once per subject per 30 s. The hub validates it with its own issuer configuration and reads the claims from it. It creates no user without an email, for an email in use, or when the sign-up rules refuse it. The creation is audited, without the subject.
- **Groups:** `groups_claim` values map to teams through `group_mapping`, else `default_group_id`; the Default group always stays. On hub-managed Microgateways the groups follow the token on the first request with it: the edge compares the token's mapped groups with the user's record (`user_token_groups`, sent with the user links) and calls the hub's `SyncTokenUser` only when they differ. The newest token counts: the hub's record has the `iat` of the last token it validated, and each edge notes (in memory) the newest one it served with the same groups. The edge then reports that token to the hub in the background (`SyncTokenUserRequest.report`; at most 10 per second, the newest per user, in memory only), and also a token it answered 503 because the hub could not decide. Edges older than 2.4 report nothing. A hub that cannot apply groups answers `FailedPrecondition`, so the edge answers 503; `Unimplemented` means a hub without the call.
- **Links** are sent to edges with the binding table, for every namespace. The entitlement IDs on them are limited to global resources and those of the edge's namespace. A change of the issuer's URL, subject claim or adapter drops the issuer's links (audited); a `$SECRET/` URL whose value changed makes them unusable until an administrator relinks.
- **Admin API** (`authz.FullAdmin`): `GET/POST /users/:id/external-identities`, `DELETE /users/:id/external-identities/:identityId`. A subject linked already answers 409.

## Proxy integration (`proxy/token_auth.go`, `microgateway/internal/api/token_auth.go`)

- For an endpoint with token auth on, native token auth runs first, before auth plugins and App keys, and the request body is never read (so no body size limit applies).
  - **Accepted:** the App must exist, be active and hold the endpoint (the existing `completeAuth` path and PostAuth plugins run). Auth plugins attached to the endpoint are not consulted.
  - **Refused:** 401, unless `allow_app_keys` is on and the credential is not a JWT; then the App key path (and any auth plugins) runs as before. A JWT always goes through token auth.
  - **Unavailable** (token auth cannot run on this gateway, or the bound App cannot be read): 503.
- **Embedded gateway:** the hook is not registered; `services.TokenAuthEndpoints` makes such endpoints answer 503. Its read of the endpoints with token auth is shared between waiting requests, bounded (5 s), and fails closed.
- **Observability:** the auth span carries `aistudio.auth.method`, `aistudio.auth.issuer` and, on refusal, `aistudio.auth.reason`. `aistudio_token_auth_refusals_total` counts refusals by reason and issuer.

## Auto-provisioning and approval

- **Trigger:** a token from an unbound client whose permissions match at least one mapping, with auto-provisioning on. The edge calls `ConfigurationSyncService.ProvisionTokenClient` (synchronous, bounded by `provision_timeout_seconds`); one call per client at a time, and each waiting request stops waiting when its own request ends.
- **Hub:**
  - A client already bound and live for the edge's namespace is READY with its App (a pull, for an edge that does not hold the App yet).
  - Otherwise the Enterprise provisioner re-matches the templates from the token's permissions itself, ignoring anything the edge proposes. Requests for one client are serialised (striped lock).
  - **New App:** union of the matched templates' LLMs, tools and datasources; the largest budget; owner the system user; named `Auto: <first template name> [<first 8 characters of the client ID>]`; global (namespace `''`) in the default Workspace, whatever the edge's namespace. The binding records the provisioned permissions and templates.
  - **No approval needed:** the App's key is activated before the binding is written; the answer is READY with the App, so the first request is served.
  - **Approval needed** (the settings default, overridden per mapping; any matched mapping requiring approval wins): the App is made inactive and flagged (`oauth2_pending_approval`) before the binding is written, and the binding is pending. If it cannot be deactivated it is deleted and the client refused. Admins are notified once per client (deduplicated notification id, linking to the App). The answer is PENDING (only for an App in the edge's namespace or global; otherwise REFUSED).
  - An approved client whose App or key is inactive is refused.
  - **An agent's App (`agent_app_id` in the request, instead of an issuer and client):** READY with the App when it is a live agent App of the edge's namespace or a global one, else REFUSED. Provisions nothing. The edge asks for the agent of a verified SVID whose binding it was sent as live, when it does not hold the App (`fetchAgentApp`), so an agent approved since the last configuration push is served without one.
  - **Later tokens from the same client:** whether a pending App still needs approval is judged on what it was provisioned with, never on the token asking. Turning approval off approves a waiting App on its client's next request once none of its mappings require approval; if a mapping was removed, it stays pending.
- **Approve:** all or nothing: activates the App and its key, clears the governance flag and approves the binding; on failure the binding is pending again and the App inactive and flagged. Activating a pending App from the Apps UI counts as approval. **Reject** deletes the App (and its binding).
- **Edge caching of answers** (`microgateway/internal/services/token_client_resolver.go`):
  - PENDING is kept for 10 minutes (asked again at once if the approval setting changes), REFUSED for 1 minute, a failed call for 10 s. An older hub (Unimplemented) is treated as a refusal.
  - READY is kept for at most 1 s, from when the answer arrived, and only while no binding table has been applied since the hub was asked, so a revocation is refused within the revocation bound.
  - A pending or refused answer about an unbound client holds while it is still unbound. One given while the table named the client (its App missing on the edge) holds only while the table is unchanged.
  - An answer that brings no agent App holds for the same times, and only while no binding table has been applied since. For an SVID, a refusal (also an older hub's) is `invalid_token` and a failed call a retryable 503.
  - A kept answer is served without waiting on a call in flight. Whether the edge holds an App is cached per configuration generation, misses included.
  - An edge without a database refuses a resolved client (`unknown_client`).

## Revocation

Bound: the same as API keys while connected (about 1 s; `ActiveActive.md`); a disconnected edge catches up through the hash check within one heartbeat (30 s). Covered: App deactivated, App credential deactivated, App deleted, owner disabled or deleted, binding removed or changed, issuer disabled or deleted. Owner disable and user delete raise `credential.changed` for each owned App credential after the commit (`services/user_service.go`), which fixes the same delay for API keys.

## UI (React admin)

- **Settings > Token authentication** (`pages/TokenAuthenticationSettings.js`; full admins; Enterprise only): Issuers (table with status and Used by, add/edit dialog with every issuer field, request header values from the secret picker, **Test connection**), Validation defaults (key cache time, maximum stale time, clock leeway), Auto-provisioning (provision Apps for unknown clients, require approval, system user, timeout) and Template mappings (template App, permission, description, approval Default/Required/Not required).
- **Endpoint section** (`components/token-auth/EndpointTokenAuthSection.js`): "Token authentication" on LLM, tool, datasource, model router, semantic router and plugin editors and detail pages: accept access tokens, accepted issuers (empty = every enabled issuer), accept App keys too. Saved right after the object, so it works on Create. Read-only without write on the object type in its Workspace.
- **App "OAuth client" section** (`components/token-auth/AppTokenClient.js`): issuer, tenant ID, client ID; the conflict error links the other App when readable; a pending App shows its provisioned permissions and templates with **Approve** and **Reject** (confirmed). Apps list: **Pending approval** filter and badges.

## Tests and acceptance (Jira criteria)

1. Live Entra ID, Okta and Auth0 tokens on a Microgateway without plugins (task 12).
2. Each refusal is a 401 with its own reason code in the logs; a token that cannot be checked for want of keys is a 503.
3. Key rotation picked up without restart; a removed key is refused.
4. JWKS unreachable: cached keys valid for the documented lifetime, failures logged.
5. A body over 4 MiB authenticates.
6. A deactivated App or disabled owner is refused on every connected edge within the API key bound.
7. `on_behalf_of` and `acting_agent` on proxy logs, chat records and agent-trace spans.
8. 402 in the Community Edition; registered through a core hook; `make enterprise-import-guard` passes.
9. Plugin 1.3.x deprecated by docs and changelog; native precedence when both are attached.
10. FIPS build: only approved algorithms and key sizes.
