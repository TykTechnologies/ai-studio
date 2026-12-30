# Token Authentication (Enterprise)

Microgateways can authenticate requests with OAuth2 **client-credentials access tokens** (JWTs) issued by your own identity provider, such as Microsoft Entra ID, Okta, Auth0 or Keycloak. A machine client gets a token from the identity provider and sends it as `Authorization: Bearer <token>`. The Microgateway checks the token's signature and claims, looks up which App the client is bound to, and serves the request with that App's access, as if the App's key had been sent.

Tokens can also name a **person**. Such a token acts as that person's AI Studio user, or lets an agent act for them: see [Tokens that name a person](#tokens-that-name-a-person).

Token authentication needs an Enterprise build and any Enterprise license. In the Community Edition its pages are hidden and its API routes answer 402.

It replaces the OAuth2 Client Credentials plugin, which is deprecated. To move from the plugin, see [Migrating from the OAuth2 Client Credentials plugin](./token-authentication-migration.md).

> **Where token authentication applies.** Tokens are checked by Microgateways managed by AI Studio (hub and spoke). AI Studio's embedded gateway, which serves Chat and the portal's direct calls, does not run token authentication: an endpoint with token authentication on answers 503 there, and is never served with App keys instead. The embedded gateway is soon to be deprecated.

> **Upgrade every Microgateway first.** An older Microgateway does not know token authentication: it keeps accepting App keys on an endpoint set to accept tokens only, and it refuses the tokens. Upgrade every Microgateway before you turn token authentication on for any endpoint.

## How it works

1. A full administrator adds a **token issuer** for the identity provider under **Settings > Token authentication**.
2. Token authentication is turned on for each endpoint that should accept tokens: an LLM, tool, data source, model router, semantic router or plugin with custom endpoints.
3. Each client is **bound to an App**, in the App's **OAuth client** section, by its issuer, tenant ID and client ID. A client belongs to one App, and an App has at most one client. With auto-provisioning on, a new client can get its App on its first request instead (see [Auto-provisioning and approval](#auto-provisioning-and-approval)).
4. On a request, the Microgateway validates the token, finds the client's App and checks that the App is active and holds the endpoint, as for an App key.

**A bound client's token gives the access of its App.** There is one exception: an agent acting for a user reaches only what that user may reach too. Scopes, roles and other claims in the token do not narrow it. The permissions claim is only used to choose templates during auto-provisioning. To narrow what a client can reach, narrow its App. To treat two kinds of token differently, use two clients, each bound to its own App.

## Token issuers

Add issuers under **Settings > Token authentication > Issuers** (full administrators). Each issuer has:

| Field | Meaning |
|---|---|
| Name, Slug | The slug identifies the issuer in logs, metrics and traces. |
| Issuer URL | The token's `iss`, https. A trailing slash is ignored when matching. Accepts a secret reference (`$SECRET/NAME`). |
| JWKS URI | Where the signing keys are, https. Leave it empty to discover it from `<issuer>/.well-known/openid-configuration`. That document's `issuer` must match the issuer URL (a trailing slash is ignored), or no keys are fetched. If they differ, first check that the issuer URL is the `iss` of the provider's tokens. If it is, set the JWKS URI to the address the provider documents for its keys; don't copy it from a document you didn't expect. Accepts a secret reference. |
| Audience | The token's `aud` must contain it: the value your identity provider issues for the APIs behind AI Studio. Required unless **Accept tokens for any audience** is on. Two issuers can share an issuer URL and be told apart by audience. |
| Accept tokens for any audience | Lets the audience stay empty, so a token the identity provider issued for any of its services, not only for AI Studio, is accepted. Leave it off and set an audience unless the provider puts no usable `aud` in its tokens. Issuers saved without an audience before 2.4.0 have it on. |
| Tenant claim | The claim holding the client's tenant. Default `tid`. |
| Client ID claim | The claim holding the client's ID. Default `azp`. |
| Subject claim | The claim holding the person's stable ID. Default `sub`. With the Entra adapter, a token without an `act` claim uses `oid` instead. |
| Permissions claim | Used to match template mappings during auto-provisioning. Default `permissions`. A JSON array or a space-separated string. |
| Identity adapter | How this provider's tokens name the person and the agent: **Generic** or **Microsoft Entra ID**. See [Who a token names](#who-a-token-names). |
| Subject mode | For the generic adapter only: whether a token without an `act` claim names a person. **Automatic** (the default), **Always a person** or **Never a person**. See [Who a token names](#who-a-token-names). |
| Create a user on first request, Email claim, Name claim, Groups claim | How people are matched to AI Studio users. See [Linking people to users](#linking-people-to-users). |
| Accept ID-JAGs at AI Studio's OAuth server | Lets an MCP client bound to an agent exchange this provider's assertion for an AI Studio token. Off by default. See [ID-JAG](./mcp-oauth.md#tokens-from-your-identity-provider-id-jag-enterprise). |
| Accept Workload Authorization Grants (preview) | Lets an agent on this provider's platform exchange a grant for an AI Studio token for LLM endpoints, once an administrator has approved it. Off by default. See [Workload Authorization Grants](./workload-authorization-grants.md). |
| Additional claims | Claims that must be present with exactly this value. |
| Request headers | Headers sent with the discovery and key requests, for example `Authorization` for a private JWKS endpoint. Each value is stored encrypted or taken from a stored secret. |
| CA bundle (PEM) | Extra CA certificates for an identity provider with a private CA. |
| Enabled | A disabled issuer's tokens are refused everywhere. |

Claim names are looked up as a whole top-level claim first, then as a dot path (`realm_access.roles`), so namespaced claims such as `https://example.com/roles` work.

**Test connection** fetches the issuer's keys as a Microgateway would and reports how many it found, or what went wrong. The issuers table shows what uses each issuer and, when Microgateways cannot use it, why: for example, a secret reference that does not resolve. An issuer that is still used by an App or an endpoint cannot be deleted; the error lists what uses it.

Request header values are never shown again once saved, and are sent only to the issuer URL's host and to a configured JWKS URI. A discovered JWKS URI on another host is fetched without them (logged as a warning). Discovery and key requests never follow a redirect to another host: the fetch fails instead. Using a stored secret in an issuer needs permission to read secrets, and a secret that an issuer uses cannot be deleted. See [Secrets Management](./secrets.md).

Identity providers on an internal network (for example an on-premises Keycloak) need `ALLOW_INTERNAL_NETWORK_ACCESS=true` on the Microgateways and AI Studio, like other outbound calls to internal addresses.

### Microsoft Entra ID

Register an application for your API, with **app roles** for the permissions you want to map, and a client application that is granted those roles (application permissions). Set the API application's manifest to issue version 2 access tokens (`"requestedAccessTokenVersion": 2`, `accessTokenAcceptedVersion` in the older manifest format).

| Field | Value |
|---|---|
| Issuer URL | `https://login.microsoftonline.com/<tenant-id>/v2.0` |
| JWKS URI | Empty (discovered) |
| Audience | The API application's **Application (client) ID** |
| Tenant claim | `tid` |
| Client ID claim | `azp` |
| Permissions claim | `roles` |
| Identity adapter | **Microsoft Entra ID (with Agent ID)** |

Bind the client with **Tenant ID** = the directory (tenant) ID and **Client ID** = the client application's Application (client) ID. The client gets a token from `https://login.microsoftonline.com/<tenant-id>/oauth2/v2.0/token` with `grant_type=client_credentials` and `scope=<API Application ID URI>/.default`.

Use the Entra adapter for people and for service clients. It identifies people by `oid`, which is the same for every application, and it recognizes Entra's agent identities. The generic adapter also recognizes an app-only token of a service client in subject mode **Automatic**, [by these claims](#service-tokens-that-automatic-recognizes).

**For Entra agents: add the optional claims.** This step is required for every Entra agent. Entra puts the [claims that identify an agent](https://learn.microsoft.com/en-us/entra/agent-id/agent-token-claims) into an access token only when the API application asks for them. Open the API application's registration, choose **Manifest**, and add these four entries to `optionalClaims.accessToken`:

| Claim | What it says |
|---|---|
| `idtyp` | That the token is app-only |
| `xms_act_fct` | What acts: an agent identity or an ordinary client |
| `xms_sub_fct` | What the subject is: a person or an agent's own user account |
| `xms_par_app_azp` | The agent identity's blueprint |

```json
{ "name": "idtyp" },
{ "name": "xms_act_fct" },
{ "name": "xms_sub_fct" },
{ "name": "xms_par_app_azp" }
```

If the manifest has `"optionalClaims": null`, as in a new registration, replace `null` with `{ "accessToken": [ … ] }` and put the four entries between the brackets. Otherwise leave all other entries of `optionalClaims` as they are, `idToken` and `saml2Token` included.

An agent whose App has a `token_client` [binding](./agent-identity.md#identity-bindings) works once these claims are set. Give it an `entra_agent` binding as well, so that the gateway refuses its tokens for a user when they lack the claims that identify the agent.

When the client of a token for a user is bound as an Entra agent and the token lacks the claims that identify the agent, or they say that the client is no agent identity, the gateway refuses the token with 401 `invalid_token`. The gateway's log and the [audit trail](./audit-trail.md#refused-gateway-requests) say which claims are missing or don't fit.

Version 1 tokens have the issuer `https://sts.windows.net/<tenant-id>/`, the Application ID URI as audience and the client in `appid`. To accept them instead, use those values. The Entra adapter reads `appid` when there is no `azp`; with the generic adapter, set the client ID claim to `appid`.

### Okta

Use a **custom authorization server** (the org authorization server's tokens are not meant to be validated by your own APIs), and an API Services application for each client.

| Field | Value |
|---|---|
| Issuer URL | `https://<your-okta-domain>/oauth2/<authorization-server-id>`, for example `.../oauth2/default` |
| JWKS URI | Empty (discovered) |
| Audience | The authorization server's audience, for example `api://default` |
| Tenant claim | `iss` |
| Client ID claim | `cid` |
| Permissions claim | `scp` (the granted scopes), or a custom claim you add to the authorization server |

Okta tokens carry no tenant claim, so the issuer serves as the tenant: bind the client with **Tenant ID** = the issuer exactly as it appears in the token's `iss`, and **Client ID** = the application's client ID.

### Auth0

Create an API (its identifier is the audience) with the **RS256** signing algorithm, and a Machine to Machine application authorized for it. HS256 tokens are always refused (`bad_signature`).

The client ID claim depends on the API's **JSON Web Token (JWT) Profile** setting:

- **RFC 9068** (`typ` `at+jwt`): the client is in `client_id`, `sub` is `<client-id>@clients`, and there is no `azp` claim.
- **Auth0** (the default): the client is in `azp`.

Neither profile has a `tid` claim, so the default tenant claim (`tid`) refuses every Auth0 token with `claim_mismatch` (`tenant claim "tid" missing`); set the claims as below.

| Field | Value |
|---|---|
| Issuer URL | `https://<tenant>.<region>.auth0.com/` (or your custom domain) |
| JWKS URI | Empty (discovered) |
| Audience | The API's identifier, the `audience` the client sends in its token request |
| Tenant claim | `iss` |
| Client ID claim | `client_id` (RFC 9068 profile) or `azp` (Auth0 profile) |
| Subject claim | `sub` (the default) |
| Subject mode | **Automatic** (the default). It recognizes the tokens of Machine to Machine applications, in both profiles, [by these claims](#service-tokens-that-automatic-recognizes). |
| Permissions claim | `scope` (the granted scopes), or `permissions` when the API has **Enable RBAC** and **Add Permissions in the Access Token** turned on |

Auth0 tokens carry no tenant claim, so the issuer serves as the tenant: bind the client with **Tenant ID** = the issuer exactly as it appears in the token's `iss`, including the trailing slash, and **Client ID** = the Machine to Machine application's client ID.

### Keycloak

Keycloak's access tokens have no `tid` claim, so the default tenant claim (`tid`) refuses every token with 401 `invalid_token`. The caller does not see the reason; the Microgateway's log does: `claim_mismatch` (`tenant claim "tid" missing`). Set the tenant claim to `iss`.

| Field | Value |
|---|---|
| Issuer URL | `https://<host>/realms/<realm>`, exactly as in the token's `iss` |
| JWKS URI | `https://<host>/realms/<realm>/protocol/openid-connect/certs` |
| Audience | The value your **Audience** mapper adds. Keycloak does not put your API in `aud` by default, so add that mapper to the client. |
| Tenant claim | `iss` |
| Client ID claim | `azp` (the default) |
| Subject claim | `sub` (the default) |
| Subject mode | **Automatic** (the default). It recognizes the tokens of service accounts; see below. |
| Groups claim | `groups`, if people should get their teams from Keycloak. The client needs a **Group Membership** mapper with that claim name. With **Full group path** off the values are plain names (`eng`), otherwise paths (`/eng`). Use the same form in **Group mapping**. |

**Service clients.** The `sub` of a client credentials token is the ID of a service account user, not the client ID. **Automatic** recognizes such a token by the claims Keycloak adds for service accounts: `client_id`, `clientHost`, `clientAddress` and `preferred_username`, [with these values](#service-tokens-that-automatic-recognizes). They come from the client's `service_account` and `profile` client scopes, so keep both scopes on the client. Without these claims, the token counts as a person's, also for [identity requirements](./agent-identity.md#identity-requirements-enterprise). If you can't add them, choose **Never a person** for a realm that gives tokens to service clients only. If the realm also signs people in, give the service client a **Hardcoded claim** mapper that sets `sub` to its client ID. The mapper applies to every token of that client, so add it only to a client that no person signs in through; otherwise use a separate client for the service.

The issuer serves as the tenant: to bind a client, use **Tenant ID** = the issuer exactly as it appears in the token's `iss`, and **Client ID** = the Keycloak client's client ID.

## Who a token names

After a token is validated, the issuer's **identity adapter** decides who it is about: a person (the subject), an agent (the actor), or both.

**A token with an `act` claim** (RFC 8693) was delegated, with either adapter: `sub` is the person and `act.sub` the agent acting for them.

**Generic, without `act`.** The **subject mode** decides:

| Subject mode | The token names |
|---|---|
| Automatic | The client itself, when the subject is the same as the client ID claim you set, `client_id` or `azp`, or the token is a [service token of Keycloak, Auth0 or Entra](#service-tokens-that-automatic-recognizes). Otherwise a person. Without a subject, the client itself. |
| Always a person | A person. Without a subject, the client itself. |
| Never a person | The client itself. |

The subject is `sub`, or the subject claim you set. A token without it names no person, in every mode.

**Microsoft Entra ID, without `act`.** The adapter reads Entra's own claims. People are identified by `oid`, not `sub`:

| Entra token | The token names |
|---|---|
| An agent identity signed in as its own agent user | The agent |
| An agent identity acting on behalf of a user | The user, and the agent acting for them |
| App-only (`idtyp` is `app`, or `roles` without `scp`) | The client |
| Delegated (`scp`) through an ordinary client | The user |
| Anything else | The client. It never becomes a person. |

> **Service clients of another provider.** Look at a token of such a client. If its `sub` is not the client ID, **Automatic** takes it for a person: a client bound to an [agent](./agent-identity.md#agents) is then refused with 403 `subject_not_provisioned`, and the calls of a client bound to any other App count as a person's, also for [identity requirements](./agent-identity.md#identity-requirements-enterprise). Choose **Never a person** if the issuer gives tokens to service clients only. If it also signs people in, have the provider put the client ID in `sub` of the service client's tokens.

### Service tokens that Automatic recognizes

With the generic adapter, a token without `act` is a service token when everything in one of these lists is true. The *client* is the value of the issuer's **Client ID claim** in the token. The other claims are read under the names below, whatever claims you set for the issuer.

**Keycloak**

- `azp` is the client.
- `client_id` is the client (`clientId` in older versions).
- `preferred_username` is `service-account-` followed by the client in lower case.
- `clientHost` or `clientAddress` is there and not empty.

**Auth0**

- `azp` or `client_id` is the client. If the token has both, both are.
- `sub` is the client followed by `@clients`.
- `iss` has the form `https://<host>/`.
- `gty` is `client-credentials`, or the token has no `gty`.

**Entra**

- `azp` or `appid` is the client. If the token has both, both are.
- `tid` is there, and is also a part of the path of `iss`.
- There is no `scp`. An empty one or `/` counts as none.
- `idtyp` is `app`. Or `sub` is the same as `oid`, and the token has neither `tfp` nor `acr`.

If something in the list is missing or different, the token names a person, unless its subject is the client or it has none, as in the [table above](#who-a-token-names).

## Tokens that name a person

What such a token may do depends on its client:

| The token's client is | The request gets |
|---|---|
| Bound to an agent App | The agent's access, narrowed to what the user may reach. See [What an agent may reach for a user](./agent-identity.md#what-an-agent-may-reach-for-a-user). |
| Bound to any other App | That App's access. The person is recorded only, unless an agent acts for them. |
| Not bound | The user's own access: what one of their projects gives them, narrowed to what the user's teams give them. If an agent acts for them, the agent's access, narrowed to what the user's teams give them. |

In the first and last case the person must be [linked to an AI Studio user](#linking-people-to-users).

When an [agent](./agent-identity.md#agents) acts for the person (the token's verified actor is an agent), the request also gets no more than the agent and the user may reach, and the person must be linked to a user, through any of these clients. For a client bound to any other App, that means only what the App, the agent and the user may all use.

**Which App pays.** A request through a bound client counts for that client's App: its usage, rate limits and budget. That is also so when an agent with an App of its own acts through the client. The usage record still names the agent, and a suspended agent is refused. Without an agent, a request through a client bound to an App that is not an agent does not count towards the person's own [budget](./budgeting.md#budgets-per-user-and-per-agent-type-enterprise) or rate limits.

A person linked to a **disabled** user is refused in all three cases, with 403 `subject_not_provisioned`. Enabling the user ends that. Disabling a user also ended their project memberships, so add them to their projects again if they need their own access.

A client whose App is switched off counts as bound: its tokens are refused, and do not fall back to the user's own access.

A service token names no person. The agent it belongs to can name one in the `X-Tyk-User-Id` header, if an administrator allows it. That name is recorded as `asserted` and gives no access: see [Let an agent name the user it acts for](./agent-identity.md#let-an-agent-name-the-user-it-acts-for).

### Acting as the user

A person's token through an unbound client, with no agent acting for them, works like the user's [personal key](./projects-members.md#personal-key). It is charged to the project named in the `X-Tyk-Project` header, or to the user's default project. Unlike a personal key, it reaches only what the project gives the user **and** the user's teams give them through their catalogs. What the teams don't give is refused with 403 `subject_not_entitled`. An administrator is entitled to everything, so for an administrator only the project's limits apply.

It needs:

- **Personal keys** switched on in the project settings.
- **An active membership** in the project.
- **Full credential sync** on the Microgateway: `EDGE_CREDENTIAL_SYNC=full` (Enterprise). A Microgateway that loses contact with AI Studio serves these tokens until its credential list is older than `EDGE_CREDENTIAL_SYNC_MAX_AGE` (24 hours by default). Then it answers 503 with `Retry-After` until a sync succeeds.

A linked user without any project is refused with `subject_not_provisioned`, unless [auto-provisioning](#auto-provisioning-and-approval) gives the client an App.

An agent acting for a user needs neither a project membership nor full credential sync.

### Linking people to users

AI Studio finds a person by the issuer and their subject ID. The email address never decides who somebody is. There are two ways to make the link:

- **By hand:** open the user's page and add the issuer and subject under **External identities** (full administrators).
- **Automatically:** turn on **Create a user on first request** on the issuer.

With automatic creation:

1. The person's first request is refused with 403 `subject_not_provisioned`, and the Microgateway sends the token to AI Studio. Each Microgateway asks at most once every 30 seconds for each person.
2. AI Studio validates the token itself, then creates and links the user. The name and email come from the **Name claim** and **Email claim**.
3. The link reaches the Microgateways, and a retry succeeds. A person who acts through an unbound client must first join a project; until then, the refusal stays.

No user is created when the token has no email, or when a user with that email exists already. Link that user by hand.

**Teams.** Set a **Groups claim** to give users their teams from the identity provider. **Group mapping** turns claim values into teams. If no value maps, the user gets the **Default team**, when one is set. Everybody keeps the built-in Default group.

**When teams change.** With a groups claim, a person's teams follow their tokens:

- On the first request with a token that has other groups, the Microgateway asks AI Studio to update the teams, and then serves the request with the new access. A token with the same groups is served without asking.
- The newest token counts. A token that was issued earlier, and is still valid, is served with the teams the person has now.
- A token that would change the teams needs an `iat` claim (when it was issued). Without one, or with one in the future, it is refused with 401.
- A token without the groups claim gives the Default team, as at SSO sign-in. Two kinds of token leave the teams as they are: one where the identity provider left the groups out because there are too many (Microsoft Entra ID), and one that names an [agent](./agent-identity.md) acting for the person.
- If AI Studio cannot be reached or cannot update the teams, a token that would change them gets 503 `credential_check_unavailable` with `Retry-After`. Tokens with unchanged groups go on working. A headless control plane cannot update teams either, so a Microgateway connected to one gives this answer until a full AI Studio has applied the change.
- Teams you change by hand stay until the person's token has other groups.
- After you change **Group mapping** or **Default team**, push the configuration to the Microgateways. Until then, tokens already in use can keep the old teams.

After a Microgateway has served a person's newer token, it reports it to AI Studio in the background, so that an older token used elsewhere does not bring back a team that was removed. Requests do not wait for this. If 10,000 people get new tokens at the same time, a Microgateway needs up to about 17 minutes to report them (calculated, not measured).

A removed team can come back if the person's newer tokens never reached AI Studio: they were not used at a Microgateway, or they expired, or the Microgateway restarted, before the report. The same applies if the newer tokens say nothing about groups, because they do not show that a team was removed. The person's next newer token with groups corrects it, and so does their next SSO sign-in. Short token lifetimes at the identity provider make this less likely. Keep the clocks of the Microgateways, AI Studio and the identity provider in sync: a token whose issue time is more than a minute ahead of the Microgateway's clock is not reported at that use.

**What drops links.** Changing an issuer's URL, subject claim or adapter deletes all its links, because the same ID could then mean somebody else. The audit trail records how many. Deleting the issuer deletes them too.

**Links are global.** Every Microgateway gets the links of all users, whatever its namespace. The access that comes with a link is limited to global resources and those of the Microgateway's own namespace.

## Validation defaults

Under **Settings > Token authentication > Validation defaults**:

| Setting | Default | Meaning |
|---|---|---|
| Key cache time | 3600 s (60 to 86400) | How long Microgateways keep an issuer's signing keys before fetching them again. A token signed with a key not in the cache also triggers a fetch, at most once every 5 minutes, so key rotation is picked up without a restart. A key the identity provider removes stops being accepted within one cache time. |
| Maximum stale time | 86400 s (at least 60) | When the issuer cannot be reached, Microgateways keep using their cached keys this long past the cache time, logging a warning on each use. After that, tokens are refused until a fetch succeeds. Longer rides out identity provider outages; shorter stops accepting a revoked key sooner. |
| Clock leeway | 30 s (0 to 300) | Allowed clock difference when checking `exp` and `nbf`. |

Key fetches time out after 10 seconds, accept at most 1 MB and 3 redirects (all on the same host), and use https only.

## Turning it on for an endpoint

LLMs, tools, data sources, model routers, semantic routers and plugins with custom endpoints have a **Token authentication** section in their editors and detail pages:

- **Accept access tokens** turns token authentication on.
- **Accepted issuers** limits which issuers' tokens are accepted. Leave it empty to accept every enabled issuer.
- **Accept App keys too** keeps App keys working alongside tokens. Off (the default), App keys are refused on this endpoint.

The setting is saved right after the object, so it can be set when the object is created. Editing it needs write permission on that object type in its Workspace; other users see it read-only. A plugin's section appears once the plugin has custom endpoints.

On an endpoint with token authentication on:

- **A JWT** is checked by token authentication, which decides: an accepted token is served, and one that is not valid gets a 401. A valid token can still be refused for who it names; see [Identity and project refusals](#identity-and-project-refusals). Authentication plugins attached to the endpoint are not consulted.
- **Anything else** (an App key) is refused, unless **Accept App keys too** is on. Then it is authenticated as before, by App key or by the endpoint's authentication plugins.

The request body is never read for token authentication, so large requests authenticate as small ones do.

## Binding clients to Apps

The **OAuth client** section of App Create, Edit and Detail binds one client to the App: its **Issuer**, **Tenant ID** and **Client ID**, as the tokens carry them in the issuer's tenant and client ID claims. Editing it needs write permission on Apps, and an administrator if the issuer accepts [Workload Authorization Grants](./workload-authorization-grants.md#approve-an-agent). A client that another App already holds is refused, with a link to that App when you can read it.

The App must still hold the endpoint: a token for an App that does not hold an LLM is refused there, as its key would be.

## Auto-provisioning and approval

With auto-provisioning, the identity provider drives App creation. You map permission values from the token to **template Apps** once. From then on, a token from a client with no App whose permissions match one or more mappings gets an App on its first request.

Under **Settings > Token authentication**:

- **Auto-provisioning:** **Provision Apps for unknown clients**, **Require approval before a provisioned App can be used** (the default for every mapping), the **System user** that owns provisioned Apps, and the **Provisioning timeout** (default 10 s, 3 to 30): how long a Microgateway waits for the new App. Auto-provisioning needs a system user and at least one template mapping.
- **Template mappings:** a **Permission** value, the **Template App**, a description and an **Approval** override: Default, Required or Not required.

A provisioned App gets the union of the matched templates' LLMs, tools and data sources and the largest of their budgets. It is named `Auto: <first template name> [<first 8 characters of the client ID>]`, owned by the system user, global, and in the default Workspace. AI Studio matches the templates from the token's permissions itself; it never takes the Microgateway's word for them. A template App that a mapping uses cannot be deleted until the mapping is changed or removed.

- **No approval needed** (no matched mapping requires it): the App is live at once and the client's first request is served.
- **Approval required** (any matched mapping requires it): the App is created inactive and flagged, and its client is refused (`pending_approval`) until an approver acts. Administrators get one notification, linking to the App. The Apps list has a **Pending approval** filter. On the App's page, **Approve** activates it (needs permission to publish Apps; activating the App from Apps also approves it) and **Reject** deletes it (needs permission to delete Apps). Review and edit the App's grants and budget before approving.

A waiting client is not asked about on every request: Microgateways remember a pending answer for 10 minutes and a refusal for 1 minute. Whether a waiting App still needs approval is judged on what it was provisioned with, never on a later token. Turning approval off approves a waiting App on its client's next request once none of the mappings it came from require approval. If one of those mappings has been removed, it stays waiting for an approver.

## Revocation

A client stops being accepted when its App is deactivated or deleted, its App's key is deactivated, the App's owner is disabled or deleted, its binding is removed or changed, or its issuer is disabled or deleted. Connected Microgateways refuse it within about a second, as for App keys. Disabling a user stops the tokens that name them just as fast, through every client. A suspension that arrives while a Microgateway stores a new configuration takes effect when that is done, which can take a few seconds with thousands of Apps. A Microgateway that was disconnected catches up within one heartbeat (30 s) of reconnecting. Microgateways keep the last list of bound clients across restarts, so a revoked client stays refused from the first request after a restart.

A Microgateway that is cut off from AI Studio goes on accepting tokens from what it last received, for `EDGE_CREDENTIAL_SYNC_MAX_AGE` (24 hours by default, `0` for no limit). This applies with and without full credential sync. After that it answers 503 `credential_check_unavailable` with `Retry-After`, and accepts tokens again as soon as it is back in contact. It also answers 503 until then if its clock is set back by more than 5 minutes, unless the limit is `0`.

A Microgateway that cannot reach AI Studio when it starts exits, unless `EDGE_START_FROM_LAST_KNOWN_GOOD=true` is set and it has a stored configuration it can use (see [Starting without a control plane](./edge-gateways.md#starting-without-a-control-plane)). If it does start, the time it was cut off before the restart counts towards the limit. After an upgrade from an earlier version it has nothing confirmed yet, so it answers these tokens with 503 until it is in contact, unless the limit is `0`. With a changed `ENCRYPTION_KEY` it cannot read the stored configuration, so it does not start until it can reach AI Studio.

AI Studio confirms the list with every heartbeat. Set `EDGE_CREDENTIAL_SYNC_MAX_AGE` to at least twice `EDGE_HEARTBEAT_INTERVAL` (30 s by default). With a lower value a Microgateway can refuse valid tokens between two heartbeats while it is connected. The Microgateway logs a warning at start when the value is too low.

## FIPS

Tokens signed with RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384 or ES512 are accepted; HMAC (`HS256` and the like) and `none` are always refused. In a [FIPS build](./fips.md), RSA keys must be at least 2048 bits.

## Troubleshooting

A token that is not valid gets a plain 401, with no detail for the caller. A token that cannot be checked, because the Microgateway has no usable signing keys for its issuer, gets a 503 (`jwks_unavailable` below). The Microgateway logs the reason in the `reason` field, never the token itself:

| Reason | Meaning |
|---|---|
| `missing_credential` | No bearer token. |
| `malformed_token` | Not a well-formed JWT. |
| `wrong_type` | The token is an authorization grant (`typ` `oauth-id-jag+jwt` or `oauth-wag+jwt`), not an access token. The client must exchange it at AI Studio's token endpoint: see [ID-JAG](./mcp-oauth.md#tokens-from-your-identity-provider-id-jag-enterprise) and [Workload Authorization Grants](./workload-authorization-grants.md#get-a-token). |
| `unknown_issuer` | No enabled issuer accepted by the endpoint matches the token's `iss`. |
| `bad_signature` | The signature does not verify, or the algorithm or key is not accepted. |
| `unknown_key` | No signing key matches the token's `kid` (keys are fetched again at most once every 5 minutes). |
| `wrong_audience` | The token's `aud` does not contain the issuer's audience. |
| `expired`, `not_yet_valid` | `exp` or `nbf`, after the clock leeway. |
| `claim_mismatch` | An additional claim does not match, or the tenant or client ID claim is missing. |
| `jwks_unavailable` | The keys were never fetched, or could not be fetched again and are past their maximum stale time. The answer is 503 `credential_check_unavailable` with `Retry-After`, not 401. The reason is on the span and in the metric; the log has a warning, not repeated for every request. |
| `issuer_unusable` | The issuer's configuration could not be used on this Microgateway, for example a secret reference that does not resolve. |
| `unknown_client` | The client is not bound to an App, and was not provisioned one. Or its App, the App's key or the App's owner is switched off; the log line says which App. |
| `pending_approval` | The client's App is waiting for approval. |
| `app_inactive` | The client's App is inactive. |
| `agent_unproven` | The client of a token for a user is bound as an Entra agent, and the token lacks the claims that identify the agent. The log line names them. Add the [optional claims](#microsoft-entra-id) to the API application. Or the claims say that the client is no agent identity: check that the binding names one. |
| `agent_tenant_mismatch` | The token names an agent, and none of the agent's `entra_agent` or `token_subject` bindings for that ID has the token's tenant ID. Check the agent's [bindings](./agent-identity.md#identity-bindings). If one has a wrong tenant ID or none, remove it and add it again with the agent's tenant ID. |

### Identity and project refusals

A valid token that names a person, or an agent, can be refused with a code the caller sees. The codes are the same on every kind of endpoint, plugin endpoints included:

| HTTP | Code | What to do |
|---|---|---|
| 403 | `subject_not_provisioned` | Link the person to a user, enable the user if it is disabled, or have them join a project. For a service client, see [Who a token names](#who-a-token-names). |
| 403 | `subject_not_entitled` | The user may not reach this resource, with their own token or through an agent acting for them. If they should, add it to a catalog of one of the user's teams. Plugin endpoints always refuse [tokens that act as or for a user](./plugins-custom-endpoints.md#agents-personal-keys-and-identity-provider-tokens). |
| 403 | `agent_suspended` | The agent is suspended or revoked, or its App, key or owner is switched off. |
| 403 | `on_behalf_of_not_permitted` | Leave out `X-Tyk-User-Id`, or have an administrator [allow the agent to name its users](./agent-identity.md#let-an-agent-name-the-user-it-acts-for). |
| 403 | `project_not_allowed` | The user is not a member of the named project, or personal keys are switched off. |
| 400 | `project_required` | Send `X-Tyk-Project`, or have the user choose a default project. |
| 403 | `membership_suspended` | The user's membership in the project is suspended. |
| 403 | `user_tokens_unavailable` | Set `EDGE_CREDENTIAL_SYNC=full` on the Microgateway. If it is set, the control plane does not offer credential sync. |
| 503 | `credential_check_unavailable` | Retry after the time in `Retry-After`. The Microgateway's credential list, client bindings or agents have not synced yet, or AI Studio last confirmed them longer ago than `EDGE_CREDENTIAL_SYNC_MAX_AGE`. Or it has no usable signing keys for the token's issuer; check that it can reach the issuer. Or the person's [teams](#linking-people-to-users) could not be updated; the Microgateway's log says why. |

[Agent Identity](./agent-identity.md#error-codes) lists the other identity codes.

The `aistudio_token_auth_refusals_total` metric counts refusals by reason and issuer, and the request's auth span carries `aistudio.auth.method`, `aistudio.auth.issuer` and `aistudio.auth.reason` (see [Observability](./observability.md)). An accepted request is recorded with auth method `token` and the identity the token gave it: see [Identity in analytics](./agent-identity.md#identity-in-analytics).

A 503 without that code means token authentication cannot run: on AI Studio's embedded gateway, on a Community Edition Microgateway, or when the Microgateway cannot read the client's App.

## API

| Route | Who |
|---|---|
| `/api/v1/token-auth/issuers` (and `/{id}`, `POST /{id}/test`) | Full administrators |
| `/api/v1/token-auth/settings` | Full administrators |
| `/api/v1/token-auth/template-mappings` (and `/{id}`) | Full administrators |
| `GET /api/v1/token-auth/issuer-options` | Anyone who can set token authentication on some endpoint or App (names only) |
| `GET/PUT /api/v1/{llms,tools,datasources,model-routers,semantic-routers,plugins}/{id}/token-auth` | Read or write on that object type |
| `GET/PUT/DELETE /api/v1/apps/{id}/token-binding` | Read or write on Apps |
| `POST /api/v1/apps/{id}/token-binding/approve` | Publish on Apps, and an administrator for some [agents](./agent-identity.md#approve-and-reject) |
| `POST /api/v1/apps/{id}/token-binding/reject` | Delete on Apps |
| `GET /api/v1/apps?token_approval=pending` | Apps awaiting approval |
| `GET/POST /api/v1/users/{id}/external-identities`, `DELETE .../{identityId}` | Full administrators |

See the API reference for the request and response bodies.
