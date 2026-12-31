# Agent Identity

One identity context per authenticated gateway request: the subject it is for, the actor making it, the OAuth client, the registered agent, and how strongly each was established. Analytics, spans, plugins and access policy all read it.

- **Contract:** Agent Identity Contract v1 (internal, shared with Tyk Gateway). Field names, error codes, headers and span attributes in code match it. A new name needs a change-log entry there first. "R*n*" and "section *n*" below refer to it.
- **Jira:** TAS-84. **User docs:** `docs/site/docs/agent-identity.md`.
- **Not this feature:** the agent-plugin feature (`AgentConfig`, `/api/v1/agents`, SDK `AgentPlugin`), labelled **Managed Agents** in the UI.

## Decisions

1. **An agent is an App of kind `agent`**, not a new entity. `agent_id` is that App's ID.
2. **`on_behalf_of` and `acting_agent` keep their names**: the RFC 8693 subject, and the actor or else the client (R4). Code that needs a real actor reads `IdentityContext.Actor`.
3. **The identity provider is the system of record** for token-based identity. AI Studio validates tokens and issues no identities to upstreams.
4. **Edition split.** Community: agent Apps, key and OAuth client bindings, attribution, telemetry. Enterprise: everything token-based, project members, delegation and identity requirements.
5. **Fail closed.** An unverified value, an unknown user or an unreadable entitlement never widens access.

## Identity context (`pkg/authidentity`)

`IdentityContext` holds inputs only. `Assurance`, `DelegationMode`, `DelegationDepth` and `SubjectAsserted` are methods, recomputed when a context is decoded, so no claim or peer can set them. It never holds a token, key or raw `jti` (`SetTokenJTI` keeps an HMAC). Its JSON is the section 3 shape. `authidentitypb` converts it to the wire.

`Identity` embeds it and adds what is AI Studio's own: the auth method, the auth plugin and its claims, the agent's name and minimum assurance, and `Delegated`.

**How the proxy builds it** (`proxy/auth_identity.go`):

| Credential | Subject | Actor and client | `credential_type` |
|---|---|---|---|
| A project member App's secret (R7) | the member, verified | none | `app_secret` |
| An agent App's secret (R7) | none | the agent's App ID as the actor, verified | `app_secret` |
| Any other App's secret | none | none | `app_secret` |
| Personal key (R7) | its owner, verified | none | `api_key` |
| Studio OAuth token (R6) | the consenting user, verified | client | `oauth_opaque` |
| Sign-in token (R13, Microgateways only) | the user who signed in, verified | the sign-in client | `oauth_opaque` |
| OAuth token issued for an ID-JAG (R5) | the assertion's `(iss, sub)`, verified | its `act`, and client | `oauth_opaque` |
| OAuth token issued for a Workload Authorization Grant (Microgateways only; [TokenAuth.md](TokenAuth.md)) | none | the grant's `(iss, sub)` as the actor, verified, and client | `oauth_opaque` |
| Identity provider JWT (R2 to R4; Enterprise adapters) | from the issuer's adapter | from the adapter | `jwt` |
| Auth plugin | what it returned: `verified` only if it was given a credential, else `declared` | the same | `api_key` |

A SPIFFE SVID on a Microgateway (Enterprise) gives an attested actor: `svid_jwt` or `svid_x509`, also when it acts for the user of a token beside it ([TokenAuth.md](TokenAuth.md)). The contract's `session` and `mtls` types are defined, but nothing sets them yet. An `asserted` subject comes only from the on-behalf-of hint (below).

**App keys on a Microgateway.** The hub sends each App's kind (`AppConfig.kind`), stored in the edge's `apps.kind`. Only `project_member` is acted on (`database.App.MemberKey`): agents are the registry's to know (`SetAgentKeyActor`). An App stored without a kind names nobody. An empty kind means unknown (an older hub replica) and never clears a stored one. A plugin's `StoreApp` keeps the kind too, unless it changes the App's user: the kind is then cleared until the hub sends the App again, so a plugin cannot make a key count as a user it picked.

**Agent type, managed policy, session** (`sources.go`, `ApplySources`). Agent type precedence is registry, sign-in token, declared header, detected. A declared value that disagrees with a verified one sets `AgentTypeConflict` or `ManagedPolicyConflict`: information only. `X-Tyk-Agent-Type` and `X-Tyk-Policy` are stripped before the request goes upstream. Headers that are malformed or sent twice are ignored. Detection and sessions: [CodingAgents.md](CodingAgents.md).

**On-behalf-of hint** (R9, `proxy/on_behalf_of_hint.go`, `pkg/authidentity/assert_subject.go`). `ApplyOnBehalfOfHint` reads `X-Tyk-User-Id` once the agent is resolved, and once per request, on the LLM, tool and data source routes and on plugin endpoints with `require_auth`.

- **Permitted** (`apps.may_assert_subject`, and `assert_subject_pattern` matches; empty is any value): the subject, `asserted`. It replaces a declared subject, never a verified one, and never resolves to a user, so it changes no access, budget or limit. `HintReplaced` keeps the subject it replaced: `VouchedSubject` is what post-auth plugins get as the user ID.
- **Any other**, a malformed or repeated one included: `GATEWAY_ON_BEHALF_OF_HINT` is `ignore` (default; recorded as `declared` when the request has no subject) or `reject` (403 `on_behalf_of_not_permitted`, before any post-auth plugin runs). Both are reported to the audit trail ([AuditTrail.md](AuditTrail.md)). An ignored hint is never used for the vendor's end-user field.
- **Only a full administrator** changes the two columns. The service refuses it too (`ErrSubjectAssertionAdmin`), and `models.SetAppSubjectAssertion` is their only writer after the create: they are `AppGuardedColumns`, so a save of the whole App leaves them alone. They reach edges in the agents list.
- **The embedded gateway** leaves `AuthHooks.OnBehalfOfHint` empty, so the header is for agent tracing only there.

**Loopback.** The `/ai/` hop hands the identity to the inner hop in `X-Tyk-Auth-*` headers, trusted only with the process's own token and stripped from everything else.

**Conformance vectors:** `pkg/authidentity/identityvectors/vectors/`, shared by the core, Enterprise and Microgateway tests.

## Agent Apps

- **Model** (`models/app_kind.go`): `apps.kind` (`app`, `project_member`, `agent`), `owner_type` (`user`, `project`), `agent_type`, `agent_status` (`active`, `suspended`, `revoked`), `min_assurance`, `may_assert_subject`, `assert_subject_pattern`. Kind and owner are set on create. Use `App.OwnerUserID`, `OwnedBy` or the `UserOwnedApps` scope for ownership, never `UserID`: on a project-owned App that is only the creator.
- **Bindings** (`models/app_binding.go`): `app_token_bindings` rows with a kind. An identity resolves to one App. An App has at most one `token_client`, which keeps its own route and approval flow (`/apps/{id}/token-binding`).
- **Status** (`services/app_agent.go`): `SetAgentStatus` writes the status first, then switches the key (`suspended_reason` `agent_suspended`), so a failed key switch still refuses the agent. Reactivating turns on only a key that the suspension turned off. The App's Tyk MCP keys follow in the same request (`syncAppMCPGrants`), after the edges are told; `MCPKeyWarnings` puts the keys Tyk has not confirmed to be off into the answer's `warnings`. See `TykMCPIntegration.md` §7.4.
- **Awaiting approval** (`awaitingApproval` in `models/app_agent_portal.go`): the one rule for the shown status, as a query condition. It is not stored: an agent outside a project waits with `agent_status` `active`, an agent member of a project with `suspended`. One outside a project that is suspended before its approval does not count as waiting: it is shown and filtered as `suspended` until it is reactivated. `AgentsWithShownStatus` filters both lists by it, and `AgentsAwaitingApproval` sets `awaiting_approval` in `GET` and `POST /apps`, `GET` and `PATCH /apps/{id}`, the answers of `activate`, `deactivate` and the status routes and the portal's routes. The admin agent page approves and rejects through `/apps/{id}/token-binding/approve` and `/reject`; for an agent outside a project with only its own key, through `activate-credential` and `revoke`. Every route that switches on the key of an agent that awaits approval needs `apps:publish` (`mayApproveAppKey` and `mayApproveCredential` in `api/authz_publish.go`; `refuseUnapprovedAgentKey` in `services/app_key.go` decides under the App's lock). An agent outside a project that is flagged but has no pending binding left is still decided by the token binding routes (`awaitsWithoutPendingBinding`) until its App is switched on. That clears the flag (`clearAwaitingApproval`): then only its key awaits approval, and a rejection through the token binding routes answers 409. `/apps/{id}/reactivate` answers 409 (`ErrAgentAwaitsApproval`) for one that is not suspended.
- **Project members (Enterprise):** `project_members.kind` `agent`, `user_id` 0. The membership owns the status, so `/apps/{id}/suspend` answers 409 for them. A suspension on the members route by someone with projects write sets the same `agent_suspended_by_admin` flag as `SetAgentStatus` (`WithAgentStatusByAdmin`, `HoldAgentMember` in `services/project_member_apps.go`); a project role cannot lift it. A token mapping that names a project adds an unknown client as a `pending` member (`services/projects/agent_members.go`).

| Route | Permission |
|---|---|
| `GET /apps?kind=agent` (filters `agent_status`, `agent_type`, `min_assurance`, `user_id`, `project_id`) | `apps` read |
| `POST /apps/{id}/suspend`, `/reactivate`, `/revoke` | `apps` publish |
| `GET`, `POST /apps/{id}/bindings`, `DELETE /apps/{id}/bindings/{bindingId}` | `apps` read, write |
| `GET /apps/{id}/effective-permissions?user_id=` | `apps` read and `users` read |
| `/projects/{id}/members/agents[/{app_id}]` | project role, or `projects` read, write |
| `GET /common/agent-identities[/{id}]` | the caller's own and project agents |

Admin UI: `/admin/agent-identities`. Portal: `/portal/agents`.

## On the Microgateway

- **Snapshot:** `agent_apps` carries each agent App, whatever its status, with its approved bindings (`grpc/snapshot_agents.go`). It is not in the checksum, so a change never marks edges Pending: the same list travels live with the token binding table, and the heartbeat's `agents_hash` repairs a missed one.
- **Status push:** the suspended list travels with the token binding table (debounced by 1 s) and wins over the snapshot (`microgateway/internal/services/agent_apps.go`). The heartbeat's `agent_status_hash` repairs a missed push.
- **Older edges** have no registry. The hub sends them a suspended agent as an inactive App.
- **Resolution** (`pkg/agentregistry`): the verified actor's binding, else the client's, else the App itself when it is an agent. A subject that is bound as an agent is refused with `invalid_token`. So is a token for a user whose client is bound as an Entra agent, when it lacks the claims of an agent or they name none ([TokenAuth.md](TokenAuth.md)).
- **Tenant:** `entra_agent` and `token_subject` bindings need a tenant ID (`models/app_binding.go`). `Registry.OtherTenant` finds the agent that the token's verified actor or its subject is bound to under the token's issuer when no binding of that ID has the token's tenant. It checks the actor first, and the subject also when the actor's binding matches. The edge refuses that token with `invalid_token` (`agent_tenant_mismatch`), or with `agent_suspended` when the agent is suspended or revoked. A binding without a tenant ID counts as one with another tenant.

**Order after authentication** (`CredentialValidator.Middleware`): identity sources, project, agent resolution, on-behalf-of hint, identity requirements, delegation.

**Plugin endpoints** (`/plugins/{slug}/...`, `microgateway/internal/api/router.go`) use the same checks (`proxy.ResolveRequestAgent`, `proxy.CheckAgent`), in this order: agent, on-behalf-of hint, project, identity requirements. A personal key's project is resolved before them. A personal key continues as the user's member App. A token that acts as or for a user is refused with `subject_not_entitled`, since entitlements name no plugin endpoints. When the acting agent's App is another than the authenticated one, the plugin gets only the plugin resource instances both hold; the management API still shows the authenticated App's own. A check that can't run is answered with 503.

**Sign-in tokens** (R13): an OAuth token with scope `llm` and a `SignInBinding` (agent type, project, policy pack). The policy pack is resolved each time a token is issued, a refresh included. The binding travels in `AccessTokenConfig.sign_in`, in the snapshot and in `ValidateAccessToken`, and is stored in the edge's `access_tokens.sign_in_*` columns.

- `proxy.Config.SignInTokensOnLLMRoutes`, set only by the Microgateway, serves them on `/llm/`, `/ai/`, `/anthropic/` and the unified `/v1`, including its model list. Without a binding, a token with scope `llm` is refused.
- On an Anthropic endpoint (`/llm/` with an Anthropic LLM, and `/anthropic/`) it may also come in `X-Api-Key`, if there is no `Authorization` header: GitHub Copilot CLI sends every credential that way. `accessTokenInAPIKey` turns a valid one into a bearer token after token authentication has run, so the same checks decide. Only values with the prefix of access tokens are looked up.
- The App must be active, hold the LLM, belong to the token's user, match the binding's project, and not be an agent's (`oauthTokenAppRefusal`).
- An endpoint with token authentication on refuses them unless it also accepts App keys, since they are not JWTs.
- An endpoint with auth plugins refuses them (`AuthHooks.AuthPluginsAttached`); when its plugins cannot be read, the answer is 503.
- The binding's agent type (source `token`) and policy pack (verified) are on the identity before the `post_auth` hook runs.
- Disabling or deleting a user revokes their tokens. Edges get it as `oauth.tokens.revoked`.

**The embedded gateway** refuses a suspended or revoked agent (401 when its key is switched off, which is checked first, else 403 `agent_suspended`), and enforces the requirements of LLMs and data sources. It has no agent registry, so it records no `agent_id` and does not apply an agent's own `min_assurance`. It does not run token authentication, and refuses every OAuth token on LLM routes.

## Identity requirements

`min_assurance`, `require_subject`, `max_delegation_depth` and `required_acr` are columns on `llms` and `datasources` (`models/identity_requirements.go`), and are checked in that order (`Requirements.Check`). They do not exist for tools or MCP servers.

- `authidentity.Enforce` needs the enforcer that the Enterprise build registers. Without one, a resource with any requirement is refused, never served.
- They cover gateway requests only. Studio chat and a plugin's `QueryDatasource` do not check them.
- On `/ai/`, a slug that names a router is checked on the inner hop, against the LLM it picked.
- Edges report the capability `identity_requirements_enforced`. A write that would give a resource new requirements is 409 while a connected edge that would receive it lacks the capability, and 402 in the Community Edition (`api/identity_requirements_gate.go`).
- An agent's own `min_assurance` goes through the same gates (`checkAgentMinAssuranceWrite`) on every write: App create and update, PUT by external ID, and adding a project's agent member. A stored level can be cleared, or sent back unchanged, in either case. A Community edge refuses every call as an agent that has one.

## Delegation policy (`pkg/delegation`, `proxy/delegation.go`)

Effective access is the App's grants intersected with the user's group entitlements. The gateway and the preview share the same code. The preview also refuses every permission, with `agent_off`, when the agent is not served; `services.AppsNotServed` decides that for the preview and for the snapshot sent to edges.

- **Applies when** `Identity.Delegated` is set: an agent's token acting for a resolved user, a token acting as its own user (R12), or a token issued for an ID-JAG. Personal keys, sign-in tokens and OAuth consent tokens are not narrowed, by design.
- **Admins** are unrestricted on the user side. The App's grants still bound them.
- **Refusals:** 403 `subject_not_entitled`; 503 when entitlements cannot be read. A nil or undecodable entitlement holds nothing.
- **Routers:** a Model Router that the user does not hold may pick only LLMs the user holds. A Semantic Router that the user does not hold has no candidates (403).
- **Propagation:** changes to memberships, group catalogues and catalogue contents publish `system.entitlements.changed` (debounced, at most 1 s). Edges get them as token user link deltas in about 1 to 2 s.
- **Namespaces:** user links are sent to the edges of every licensed namespace. The entitlement IDs on them are narrowed to global resources and the namespace's own.

## Errors

`pkg/authidentity/errors.go` has the codes and their HTTP statuses. `respondIdentityError` sends the code only, logs nothing itself (the caller logs the detail, except for the embedded gateway's `agent_suspended` refusals), adds `WWW-Authenticate` to a 401, and marks the span.

## Telemetry

- **Spans** (`pkg/authidentity/identityspan`): the section 8 attributes on the hop span and on exported agent-trace spans. `decision` and `deny_reason` record the outcome. The generated table in `agent-tracing.md` lists them.
- **`user.id`** follows `AGENT_TRACING_EXPORT_USER_ID_MODE`. Edges get the hub's mode and derived pseudonym key in the snapshot (Enterprise), encrypted, and hold the key in memory only. Without a key they send no `user.id`.
- **Analytics** (`models/analytics_identity.go`): the section 9 columns on `proxy_logs`, `llm_chat_records` and `tool_call_records`, all nullable. The contract's `user_id` is stored as **`identity_user_id`**, because the existing `user_id` column is the App's owner. API responses use the contract's names (`IdentityExport`).
- **Report:** `GET /analytics/identity-usage`, grouped by `agent_id`, `user_id` or `agent_type_id`, at most 1,000 rows. Guardrail judge calls (`models.GuardrailJudgeInteraction`) are left out: their records have the judged request's identity, but are the judge LLM's spend. A null `interaction_type` counts as an ordinary call. Partial indexes on `llm_chat_records` for agent and user are built without blocking writes on Postgres (`models/concurrent_index.go`).
- **Inferred trace sessions** are keyed by credential and, when there is one, the subject, so one session never mixes users.
- **Vendor end-user field** (`proxy/vendor_end_user.go`, `llms.vendor_end_user_id`, off by default): an HMAC of the subject, else the actor, else the client, under a key derived from `MICROGATEWAY_ENCRYPTION_KEY` (`ENCRYPTION_KEY` on an edge). OpenAI `safety_identifier`, Anthropic `metadata.user_id`.

## Plugin SDK

`Context.Identity` in `post_auth` and the response hooks, and in custom endpoints with `require_auth`. Auth plugins return typed `Subject` and `Actor` on `AuthResponse`. `authidentity.FromPlugin` lowers anything unproven, `asserted` included, to `declared`.

## Schema versions

66 agent Apps and bindings (minimum reader 66), 67 vendor end-user field, 72 identity requirements, 76 analytics identity, 77 agent members (minimum reader 77), 78 project token mappings, 93 the subjects an agent may assert, 100 the origin of a token client binding.
