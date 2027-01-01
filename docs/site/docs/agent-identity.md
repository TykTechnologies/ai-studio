# Agent Identity

AI Studio records who is behind every authenticated gateway request: the **agent** making the call, the **user** it is made for, and how strongly each was proven. You use this to:

- give an automated client its own identity, budget and status, and stop it at once;
- see spend and traffic per agent, per user and per agent type;
- limit an agent acting for a user to what that user may reach (Enterprise);
- require a stronger identity for a sensitive model or data source (Enterprise).

> **Agents and Managed Agents are different things.** This page is about **Agents**: Apps with an identity of their own. **Managed Agents** are conversational agents that a plugin provides inside AI Studio (see [AI Studio Agent Plugins](./plugins-studio-agent.md)).

## What each edition has

| | Community | Enterprise |
|---|---|---|
| Agents (Apps of kind `agent`), their key and OAuth client bindings, suspend and revoke | Yes | Yes |
| Identity fields in analytics and traces | Yes | Yes |
| Agents as project members | No | Yes |
| Token bindings, and tokens from your identity provider | No | Yes |
| Narrowing an agent to its user's access | No | Yes |
| Sign-in tokens for coding tools | No | Yes |
| Identity requirements on LLMs and data sources | No | Yes |
| Assurance levels and the minimum assurance of agents | No | Yes |

## Terms

| Term | Meaning |
|---|---|
| **Subject** | Who the request is for, usually a person. Empty when an agent acts for itself. |
| **Actor** | The agent performing the request, as the token names it. |
| **Client** | The OAuth client a token was issued to. It is recorded apart from the actor. |
| **Agent** | An App of kind `agent`. Its App ID is the agent ID. |
| **Agent type** | The software making the call, such as `claude_code`. |

Each subject and actor has a **verification**:

- `verified`: it comes from a validated token, from a key that belongs to the user, or from an auth plugin that checked a credential.
- `asserted`: an agent that is [allowed to name its user](#let-an-agent-name-the-user-it-acts-for) named it. Nothing checked the name.
- `declared`: the client or an auth plugin said so, and nothing checked it. It is recorded, and never used to decide access.
- `none`: there is none.

## Agents

An agent is an App, so it has the same models, tools, data sources, budget and rate limits as any other App. On top of that it has:

| Field | Meaning |
|---|---|
| Owner | A user or, for an agent in a project, the project. Set when the agent is created. |
| Agent type | A label you choose, such as `coding`. It counts as verified in analytics. |
| Minimum assurance (Enterprise) | The lowest [assurance level](#assurance-levels) accepted for calls made as this agent. Microgateways enforce it: see [Before you set an agent's minimum assurance](#before-you-set-an-agent-s-minimum-assurance). |
| Status | `active`, `suspended` or `revoked`, or **Awaiting approval** until an administrator [approves](#approve-and-reject) the agent. |
| Identity bindings | The credentials that resolve to this agent. |

**Agents → Agent identities** in the admin menu lists them all. You can filter by status, agent type and owner, in the Enterprise Edition also by minimum assurance and project, and group the list. An agent's page shows its spend this period, when it was last seen, its bindings, and its [effective permissions](#what-an-agent-may-reach-for-a-user). The list and page need `apps` read. Spend also needs `analytics` read, and last seen needs `proxy-logs` read. For an agent that a project owns, the owner filter matches the user who created it.

**Last seen** is the agent's latest model call, or its latest MCP call through a Tyk Gateway, in the last 90 days. Calls to AI Studio's tools and to data sources don't count.

Users see their own agents and their projects' agents under **Agents** in the portal. An agent's page there lists what it can reach: models, tools, data sources and MCP servers. For each MCP server it says [who governs access](./tyk-mcp-integration.md#who-governs-access). In the Enterprise Edition it shows the [assurance level](#assurance-of-each-identity) of each of the agent's identities, like the admin page. When an identity provider alone governs everything the agent can reach, the page offers no **Suspend** and tells the user to suspend the agent at the identity provider.

### Create an agent

- **In a project (Enterprise):** open the project's **Members** tab and add an agent. It gets the project's assets, and an allocation under the project's budget. See [Agent members](./projects-admin.md#agent-members).
- **On its own:** open **Agents → Agent identities** and choose **Add agent**. The form is the App form, with an **Owner** (the user responsible for the agent), an **Agent type** and, in the Enterprise Edition, a **Minimum assurance**. It needs `apps` write. AI Studio then opens the agent's page, where you add its [identity bindings](#identity-bindings).

In the API, create an App with `kind` set to `agent`:

```bash
curl -X POST https://studio.example.com/api/v1/apps \
  -H "Authorization: Bearer $ADMIN_API_KEY" -H "Content-Type: application/json" \
  -d '{"data": {"type": "app", "attributes": {
        "name": "Support bot", "user_id": 12, "kind": "agent",
        "agent_type": "support", "llm_ids": [3], "monthly_budget": 200}}}'
```

An App's kind and owner cannot change after it is created.

### Edit an agent

**Edit agent** on the agent's page changes its agent type and, in the Enterprise Edition, its minimum assurance. A full administrator can also set [which users it may name](#let-an-agent-name-the-user-it-acts-for). You can also change the type and minimum assurance on its App's form, with everything else an App has. In the API, `PATCH /api/v1/apps/{id}` changes only the fields you send.

You cannot edit a revoked agent on its page.

A project's member agent keeps the agent type and minimum assurance it was added with. To change them, remove the agent from the project and add a new one. Removing it revokes it for good. Its allocation and status are changed in the project. Only the users it may name are set on the agent itself.

An agent's name, type and minimum assurance reach connected Microgateways as soon as they change, without a configuration push. A Microgateway that knows an App is an agent but doesn't have its details yet answers 503 `credential_check_unavailable` with `Retry-After`.

### Let an agent name the user it acts for

An agent that calls with its own key or a service token can say who it is working for in the `X-Tyk-User-Id` header. By default nobody is believed: the name is recorded as `declared`. A full administrator can allow an agent to name its users, under **Agents > the agent > Edit agent**:

| Field | API field | Meaning |
|---|---|---|
| May name the user it acts for | `may_assert_subject` | Off by default. |
| Users it may name | `assert_subject_pattern` | Exact values or `*@domain`, separated by commas. **Empty means anyone.** |

- Upper and lower case of the letters A to Z are the same.
- `*@example.com` matches `alice@example.com`, but not a subdomain such as `alice@eu.example.com`.
- Nobody else can change these fields, not even the agent's owner or someone with `apps` write. For a project's member agent they are set in the same way.
- The change reaches connected Microgateways within a second or two, without a configuration push.

A name the agent may give becomes the request's subject, with verification `asserted`. It is still only the agent's word:

- It never replaces a verified subject, such as the user of a token.
- It never raises the assurance level.
- It is never matched to an AI Studio user. The agent gets none of that person's access, budget or rate limits, and is not narrowed to them either.
- An LLM or data source whose [subject requirement](#identity-requirements-enterprise) is `verified_or_asserted` accepts it. One that needs `verified` does not.
- It counts as the end user you [tell the vendor](#tell-the-vendor-who-the-end-user-is) about.

**Any other name** comes from a caller that may not give one, or is one the agent may not use, or the header is invalid or sent twice. `GATEWAY_ON_BEHALF_OF_HINT` on the Microgateway decides what happens:

| Value | Effect |
|---|---|
| `ignore` (default) | The request is served without it. If the request has no subject of its own, a valid name shows in analytics and traces as `on_behalf_of` with verification `declared`. |
| `reject` | The request is refused with 403 `on_behalf_of_not_permitted`, also when its token or key already names a verified user. |

Set it on every Microgateway: it is not a setting in AI Studio. A Microgateway does not start with any other value. In the Enterprise Edition the [audit trail](./audit-trail.md#on-behalf-of-hints) records ignored and refused names.

These rules apply on Microgateways, including [custom plugin endpoints](./plugins-custom-endpoints.md) that require authentication. On AI Studio's own gateway the header only sets the end user of [agent traces](./agent-tracing.md#recommended-headers), as it still does everywhere.

### Before you set an agent's minimum assurance

The rules are those of [identity requirements](#identity-requirements-enterprise):

- **It needs the Enterprise Edition.** In the Community Edition, saving a level is refused with 402. A level stored under an earlier Enterprise license stays visible on the agent's page, and you can clear it under **Edit agent**.
- **Upgrade Microgateways first.** An older one ignores the level and serves the agent, so setting or changing it is refused with 409 while one that would receive the agent is connected. The answer lists them. An older Microgateway that connects later is not checked.
- **A Community Edition Microgateway refuses every call as an agent that has a level**, because it cannot check it.
- **Only Microgateways apply an agent's minimum assurance.** AI Studio's own gateway does not.

### Identity bindings

A binding says which credential is this agent. An identity can be bound to one App only.

**An identity is taken while its agent waits for approval.** If a user registers an agent in the portal with an identity provider client, binding that client to another App is refused with 409. If the client belongs to somebody else, reject the agent:

- **An agent outside a project** is deleted, and the client is free again.
- **A project's agent** is revoked and keeps its binding. To free the client, open the agent's App and, in the **OAuth client** section, choose **Remove client** and then **Save client**.

| Kind | What it names | Who may add it | Edition |
|---|---|---|---|
| `key` | The App's own credential | `apps` write | Both |
| `oauth_client` | A client of AI Studio's OAuth server | The client's owner, or an admin | Both |
| `token_client` | A token issuer's client. Set it in the App's **OAuth client** section | `apps` write, and an administrator if the issuer accepts [Workload Authorization Grants](./workload-authorization-grants.md) | Enterprise |
| `token_subject` | A token issuer's subject (`sub`) | Admins | Enterprise |
| `entra_agent` | A Microsoft Entra agent identity's object ID. The API application needs [four optional claims](./token-authentication.md#microsoft-entra-id) first | Admins | Enterprise |
| `cimd`, `spiffe` | An OAuth client metadata URL, or a SPIFFE ID | Admins | Enterprise |

`token_subject` and `entra_agent` bindings need a tenant ID, as it is in the token's [tenant claim](./token-authentication.md). For Microsoft Entra ID, it is the directory (tenant) ID. The Microgateway refuses an agent's token with `invalid_token` if none of the agent's bindings for that ID has the token's tenant ID. To correct a binding, remove it and add it again with the right tenant ID. The agent's list of bindings marks those without one.

An agent's own key works without a `key` binding: a request made with it is always that agent's. The agent is the verified actor, and no user is named.

For `spiffe` bindings, see [Workload Identity with SPIFFE](./workload-identity.md). A `cimd` binding names an MCP client by its [client metadata URL](./mcp-oauth.md#client-metadata-urls). It says which agent the client is. It does not give the client access: the user still approves an App on the consent page.

When a token names both an actor and a client, and they are bound to different agents, the actor's agent is used. A token whose *user* is bound as an agent is refused with `invalid_token`.

#### Assurance of each identity

In the Enterprise Edition, the **Assurance** column on an agent's page shows the [assurance level](#assurance-levels) that a call signed in with each identity gets:

| Identity | Level |
|---|---|
| The agent's own key, `key` | `key` |
| `token_client`, `token_subject`, `entra_agent` | `jwt` when the agent calls on its own, `delegated` when its token also proves the user it acts for |
| `oauth_client`, `cimd` | `delegated` |
| `spiffe` | `attested` |

A key that is switched off is marked **Switched off**. While it is off, calls made with any of the agent's identities are refused, not only those made with the key.

**Minimum assurance required** on the same page (Enterprise) is a setting: the lowest level accepted. Microgateways refuse a call below it.

In the API, `GET /api/v1/apps/{id}/bindings` returns the levels in each binding's `assurance_levels`, and in `own_key` for the agent's own key. `switched_off` marks a key that is off.

### Approve and reject

An agent registered in the portal awaits approval, and so does one an administrator creates, until its key is switched on. The gateways refuse its calls until then. **Agent identities** in the admin menu and **Agents** in the portal show it as awaiting approval. The status filter has a value of its own for it, and does not list it under `active` or `suspended`. The one exception is an agent outside a project that was suspended before its approval (see below).

An administrator decides on the agent's page, which offers **Approve** and **Reject** in place of the actions below. Connected Microgateways accept an approved agent's calls within seconds, without a configuration push.

| Agent | Approve needs | Reject | Reject needs |
|---|---|---|---|
| Outside a project, only its key is off | `apps` publish and `apps` write | Revokes the agent for good | `apps` publish |
| Outside a project, with an identity provider client or a SPIFFE ID that awaits approval | `apps` publish, and an administrator for a SPIFFE ID | Deletes the agent. Its identity is free again | `apps` delete |
| In a project | `apps` publish, and an administrator for a SPIFFE ID | Revokes the agent for good | `apps` delete |

**[Workload Authorization Grants](./workload-authorization-grants.md) (Enterprise, preview).** Only an administrator can approve an agent that registered with a grant, or one with a client of an issuer that accepts grants. An agent that registered with a grant is [revoked when you reject it](./workload-authorization-grants.md#reject-an-agent), not deleted, and stays refused.

Removing or replacing the SPIFFE ID of an agent outside a project before its approval does not approve the agent. You still approve or reject it as in the second row, and approving it also switches on its key. This changes once someone switches its App on: then only its key awaits approval, and you approve or reject it like an agent with a generated key.

An agent outside a project whose key someone switched off by hand awaits approval again, so switching the key back on needs `apps` publish too, also through the credentials API. Switching a key off needs only the write permission. Reactivating an agent that awaits approval is refused with 409, because it is not suspended.

An agent outside a project that was suspended before its approval shows as suspended, and the status filter lists it under `suspended`. Reactivate it first: it then awaits approval again, and you can approve or reject it.

In the API, `awaiting_approval` is a value of the `agent_status` filter of `GET /api/v1/apps` and of the `status` filter of `GET /common/agent-identities`. Agents in the answers have `awaiting_approval: true` while they wait.

### Suspend and revoke

| Action | Effect |
|---|---|
| **Suspend** | Microgateways refuse calls made as the agent with 403 `agent_suspended`. Its key is switched off and its tokens stop working. AI Studio's embedded gateway answers 401 for the switched-off key. |
| **Reactivate** | Calls are accepted again, unless the agent still [awaits approval](#approve-and-reject). A key that someone had switched off by hand stays off. |
| **Revoke** | As suspend, for good. Create a new agent to replace it. |

Deactivating an agent's App or its key, or disabling the person who owns the App, stops the agent's tokens in the same way, including those it presents with a SPIFFE ID.

Connected Microgateways get a change of status within a second or two, without a configuration push. A Microgateway keeps the last list of agents and suspended agents it was sent, encrypted in its database. One that [starts without a control plane](./edge-gateways.md#starting-without-a-control-plane) goes on refusing a suspended or revoked agent and enforcing a raised minimum assurance. If it cannot read the stored lists, it answers requests by agents with a retryable 503 until AI Studio sends them again. It does the same for every token with an actor, also when its client is bound to an App that is not an agent. The actor is who the token's `act` claim names or, for a token that names no person (client credentials grant), the client itself. The keys of such Apps go on working.

**Upgrade Microgateways while they can reach AI Studio.** One that is upgraded without a connection knows only the agents in its last stored configuration until AI Studio answers.

**Its MCP keys.** The agent's [Tyk key](./tyk-mcp-integration.md#suspending-resuming-and-revoking) on each connection is switched off with a suspend or revoke. It comes back when you reactivate the agent, unless something else keeps it off: for example, an administrator suspended the Tyk key itself, the agent's AI Studio key was switched off by hand, or no access policy is left. The answer to a suspend or revoke names each key that Tyk has not confirmed to be off, because it may still work (`warnings` in the API). The agent's page shows this only until you leave or reload it. **Portal administration → MCP credentials** goes on showing it until Tyk confirms: as **not yet switched off at Tyk**, or as an active key with an error. For an agent in a project, look there too. AI Studio tries again at every sync.

These actions need `apps` publish. For an agent in a project, suspend or remove the member instead.

Only an administrator can undo an administrator's suspension, of a standalone agent as well as of a project's agent.

The confirmation lists the MCP servers the agent can reach that AI Studio [does not govern](./tyk-mcp-integration.md#who-governs-access). Revoke the agent's access to those where it is managed.

## Assurance levels

Every authenticated request gets one level, from weakest to strongest:

| Level | What was proven |
|---|---|
| `key` | A shared secret: an App key, a personal key, or a credential an auth plugin accepted. |
| `jwt` | A token from a trusted issuer that identifies the client, but no person. |
| `delegated` | A token that proves both a person and the client or agent acting for them. |
| `attested` | A workload identity: a [SPIFFE SVID](./workload-identity.md). |

A personal key names its owner as a verified subject, and a project member's key names the member, so both meet a `require_subject` of `verified`. Their level is still `key`. Any other App's key names no user.

## Identity requirements (Enterprise)

You can set what the identity behind a gateway request must meet to reach an **LLM** or a **data source**. Open its form and expand **Identity requirements**:

| Field | API field | Meaning |
|---|---|---|
| Minimum assurance | `min_assurance` | The lowest level accepted: `key`, `jwt`, `delegated` or `attested`. |
| Subject | `require_subject` | `verified`, or `verified_or_asserted`, which also accepts a user [named by an agent that may do so](#let-an-agent-name-the-user-it-acts-for). Empty: none is needed. |
| Maximum delegation depth | `max_delegation_depth` | How many agents may be in the chain. 0 is no limit. |
| Required authentication context | `required_acr` | Space-separated `acr` values, any one accepted, for example to require multi-factor sign-in. |

In the API these are the `identity_requirements` object. Leave it out to keep the stored values, or send `{}` to clear them.

Before you set them:

- **They cover gateway requests only.** Chats in AI Studio, and plugins that query a data source through the plugin SDK, are not checked.
- **`attested` lets only workloads in** that prove a [SPIFFE identity](./workload-identity.md) to a Microgateway. It refuses everybody else.
- **Upgrade Microgateways first.** An older one ignores requirements, so saving is refused with 409 while one that would receive the resource is connected. The answer lists them.
- **Behind a router**, the requirements of the LLM that the router picks apply.
- **A Community Edition gateway** cannot check requirements, so it refuses every request to a resource that has any.
- Tools and MCP servers have no identity requirements.

## What an agent may reach for a user

When an agent's token names a user, the request reaches only what **both** may reach (Enterprise):

- what the agent's App is granted, **and**
- what the user's groups give them through their catalogs.

Anything else is refused with 403 `subject_not_entitled`. An admin is entitled to everything, so for an admin only the App's grants apply.

With a Model Router the user does not hold, the router picks only from the LLMs the user holds. With a Semantic Router, the user must hold the router itself.

**Preview it.** On the agent's page, choose a user under **Effective permissions**. The same data is at `GET /api/v1/apps/{id}/effective-permissions?user_id={id}` and needs `users` read as well as `apps` read. MCP servers are listed for information only: their Tyk proxy enforces its own keys.

The preview also shows when a Microgateway would refuse every call, and why: the user has no linked token identity, or the agent is off because it is suspended or revoked, or because its App, its key or its owner is switched off.

**Where it applies.** Hub-managed Microgateways, for tokens from your identity provider and for tokens AI Studio's OAuth server issued for an identity assertion ([ID-JAG](./mcp-oauth.md#tokens-from-your-identity-provider-id-jag-enterprise)). A person's own token, with which they [act as their user](./token-authentication.md#acting-as-the-user), is narrowed in the same way. App keys, personal keys, sign-in tokens and tokens a user consented to are not narrowed. AI Studio's embedded gateway does not accept tokens from your identity provider.

**When access changes.** Changes to a user's groups or catalogs reach connected Microgateways within a few seconds. If a user's access cannot be read, the request gets a 503. It is never let through.

When an agent acts for a person who is not linked to an AI Studio user, the request is refused with `subject_not_provisioned`. For other tokens, see [Tokens that name a person](./token-authentication.md#tokens-that-name-a-person).

## Sign-in tokens from coding tools (Enterprise)

A coding tool such as Claude Code or Codex can sign its user in to AI Studio and call models with the token it gets, instead of a stored key. To set it up, see [Sign In from Coding Tools](./coding-agent-sign-in.md). Such a request is recorded with:

- the **user** as a verified subject, and the tool's sign-in client as the client, so its assurance level is `delegated`;
- the **agent type** the sign-in client is for, such as `claude_code`, as verified (`agent_type_source` is `token`);
- the [policy pack](./coding-agent-policies.md) assigned to that agent type when the token was issued or last refreshed, if any, as verified.

Hub-managed Microgateways accept the token on LLM endpoints, for the models of the App the user approved it for. That App must be active and still belong to the user, and it is never an agent. The model list (`GET /v1/models`) works too.

On Anthropic endpoints (`/llm/` with an Anthropic LLM, and `/anthropic/`), Microgateways also accept the token in the `X-Api-Key` header, for tools such as GitHub Copilot CLI that send every credential that way. A sign-in token there only counts if the request has no `Authorization` header.

The token is refused:

- by AI Studio's embedded gateway, in either header;
- on an endpoint that has auth plugins, which authenticate it alone;
- on an endpoint with [token authentication](./token-authentication.md) on, unless it also accepts App keys;
- on data sources, tools and MCP servers;
- once its user is disabled or deleted, or the token is revoked.

Sign-in tokens are not narrowed to the user's catalogs. The App's grants decide what they reach, as with the user's own key.

## Error codes

The client gets the code only. The gateway log has the reason, on a warning with the code in its `code` field. In the Enterprise Edition, the audit trail also records `insufficient_identity_assurance`, `delegation_depth_exceeded` and `on_behalf_of_not_permitted`, and `invalid_token` when the client of a token for a user is bound as an Entra agent and the token lacks the [claims that identify the agent](./token-authentication.md#microsoft-entra-id), or they say that the client is no agent identity. It also records `invalid_token` when a token names an agent and none of the agent's [bindings](#identity-bindings) for that ID has the token's tenant ID: see [Refused gateway requests](./audit-trail.md#refused-gateway-requests). AI Studio's embedded gateway logs no such warning for `agent_suspended`.

| HTTP | Code | Meaning |
|---|---|---|
| 401 | `invalid_token` | The token's identity claims are malformed, or its user is bound as an agent. Or it is a token for a user whose client is bound as an Entra agent, and it lacks the [claims that identify the agent](./token-authentication.md#microsoft-entra-id), or they say that the client is no agent identity. Or the token names an agent, and none of the agent's [bindings](#identity-bindings) for that ID has the token's tenant ID. |
| 401 | `insufficient_user_authentication` | The user must sign in with a stronger method. `WWW-Authenticate` lists the accepted `acr_values` (RFC 9470). |
| 403 | `insufficient_identity_assurance` | The assurance level is below the minimum. |
| 403 | `subject_required` | The resource needs a request that names a person. |
| 403 | `delegation_depth_exceeded` | Too many agents in the chain. |
| 403 | `on_behalf_of_not_permitted` | `X-Tyk-User-Id` names a user the caller [may not name](#let-an-agent-name-the-user-it-acts-for), and the Microgateway is set to reject that. |
| 403 | `agent_suspended` | The agent is suspended or revoked, or its App, key or owner is switched off. AI Studio's embedded gateway usually answers 401 instead, because the agent's key is switched off. |
| 403 | `subject_not_entitled` | The user may not reach this resource. |
| 403 | `subject_not_provisioned` | The user linked to the token's subject is disabled. Or an agent acts for a person who has no linked AI Studio user. Or the token's client has no App, no agent acts, and the person has no linked user or that user has no project App that this gateway serves. |

## Headers a client can send

These describe the client. They are always `declared`, never decide access, and by default are removed before the request goes to the vendor.

| Header | Value |
|---|---|
| `X-Tyk-Agent-Type` | An agent type ID: lowercase letters, digits, `_`, `-` and `.`, at most 64 characters. |
| `X-Tyk-Policy` | The policy pack the client was set up with: `policy-id@version;checksum`. The version and checksum are optional. |
| `X-Tyk-Session-Id` | The client's session, also used by [Agent Call Tracing](./agent-tracing.md#recommended-headers). |

`X-Tyk-User-Id` has [rules of its own](#let-an-agent-name-the-user-it-acts-for).

When a declared agent type differs from the agent's own, the agent's own is kept and the trace is marked `tyk.identity.agent_type.conflict`.

Coding agents such as Claude Code and Codex are recognized without these headers. Their own session ID is used instead of `X-Tyk-Session-Id`. See [Coding Agents](./coding-agents.md).

## Identity in analytics

Proxy logs and chat records store the identity of each request to a gateway. Tool call records store it for tool calls through AI Studio's own gateway. Tool calls in AI Studio's chats, and calls to Studio tools (`/tools/{slug}`) through a Microgateway, are recorded without an App, agent or user. Records of AI Studio's own chats have the user, but no `identity` object. In the API, each proxy log has an `identity` object:

```json
{
  "on_behalf_of": "alice", "on_behalf_of_issuer": "https://idp.example.com", "subject_verification": "verified",
  "acting_agent": "support-bot", "acting_agent_issuer": "https://idp.example.com", "client_id": "chat-ui",
  "agent_id": "42", "app_id": "42", "user_id": "118",
  "delegation_mode": "on_behalf_of", "delegation_depth": 1, "assurance": "delegated", "credential_type": "jwt",
  "agent_type_id": "support", "agent_type_source": "registry",
  "session_id": "ticket-48213", "identity_contract_version": "1"
}
```

- `user_id` in this object is the AI Studio user the request was for. The log's own `user_id` is still the App's owner. The two differ when an agent acts for someone else.
- `acting_agent` is the actor or, when there is none, the OAuth client.
- `prior_actors` is present when `delegation_depth` is above 1. It lists the agents before `acting_agent` in the chain, most recent first, for example `[{"iss": "https://idp.example.com", "id": "orchestrator"}]`. It holds at most 16 entries. It is for information only: no rule reads it.
- `agent_id` is recorded by Microgateways. AI Studio's embedded gateway leaves it empty.
- `agent_type_source` is `registry`, `token`, `declared` or `detected`. Only `registry` and `token` are verified. See [Which agent type wins](./coding-agents.md#which-agent-type-wins).
- `agent_type_version` is the version the client reports, when it reports one.
- `managed_policy_id`, `managed_policy_version`, `managed_policy_verification` and `managed_policy_checksum` are the [policy](./coding-agent-policies.md) a coding agent was set up with. Only the verification `verified` can be trusted. The checksum is missing for a call without recorded usage.
- Records from before the upgrade have no `identity` object.

**Usage per agent, user or agent type:**

```
GET /api/v1/analytics/identity-usage?start_date=2026-12-01&end_date=2026-12-31&group_by=agent_id
```

`group_by` is `agent_id`, `user_id` or `agent_type_id`. You can filter by `agent_id`, `user_id`, `agent_type_id`, `agent_type_source` and `app_id`. A client can declare any agent type, so filter by `agent_type_source`: `registry` counts the types set on your agents, `token` those of sign-in tokens. The report needs `analytics` read.

The report leaves out a guardrail's calls to its [judge LLM](./guardrails.md#second-opinion-llm-judge). They are the judge LLM's spend, not the spend of the user or agent whose request was judged. Their records keep the identity, so you can still see whose request it was.

## Identity in traces

The gateway's request span carries `tyk.identity.*` attributes, such as `tyk.identity.agent.id`, `tyk.identity.assurance` and `tyk.identity.delegation_mode`. A request refused for its identity has `tyk.identity.decision` set to `deny`, and the error code in `tyk.identity.deny_reason`. The [attribute table](./agent-tracing.md) lists them all. Spans never carry tokens or keys.

`user.id` is the subject. It is hashed unless you change `AGENT_TRACING_EXPORT_USER_ID_MODE`. See [Privacy and erasure](./agent-tracing.md#privacy-and-erasure).

## Tell the vendor who the end user is

OpenAI and Anthropic accept an end-user ID so that they can act on one abusive user instead of your whole account. Turn on **Send a hashed end-user ID to the vendor** on the LLM (`vendor_end_user_id` in the API). It is off by default.

The gateway then sets `safety_identifier` (OpenAI chat completions and responses) or `metadata.user_id` (Anthropic messages) to a keyed hash of the subject, or else of the actor or client. It replaces any value the client sent, and removes it when the request names no one, as with the key of an App that is neither a project member's nor an agent. The hash uses the encryption key that AI Studio and its Microgateways share: `MICROGATEWAY_ENCRYPTION_KEY` on AI Studio, `ENCRYPTION_KEY` on a Microgateway. The values change if you rotate it.

AI Studio and its Microgateways send the same value for the same subject. One person can have several values, because it depends on how the request names them:

| The request comes with | The value is made from |
|---|---|
| The person's own key, their key in a project, or a token they got by signing in to AI Studio | Their AI Studio user. The value is the same for all of these. |
| A token from your identity provider that names the person, also when an agent acts for them | The issuer and the person's ID in the token. The value is the same for every token of that issuer with the same ID, but differs from the one above, also when the person is linked to an AI Studio user. With the Entra adapter, a token with an `act` claim has another ID (`sub`) than one without (`oid`). |
| An agent that names a user it [may name](#let-an-agent-name-the-user-it-acts-for) in `X-Tyk-User-Id` | On a Microgateway, the name the agent sent. The value differs from both others. For a name the agent may not use, and on AI Studio's own gateway, the value is the agent's own. |

An agent that acts for nobody also has one value with its own key and another with a token from your identity provider.

## See also

- [Coding Agents](./coding-agents.md): recognized agents, coding sessions and agent types
- [Token Authentication](./token-authentication.md)
- [Audit Trail](./audit-trail.md)
- [Workload Identity with SPIFFE](./workload-identity.md)
- [Workload Authorization Grants](./workload-authorization-grants.md) (preview)
- [Agent Call Tracing](./agent-tracing.md)
- [Projects for Administrators](./projects-admin.md)
- [Plugin SDK: request identity](./plugins-sdk.md#request-identity)
