# Token Authentication (Enterprise)

Microgateways can authenticate requests with OAuth2 **client-credentials access tokens** (JWTs) issued by your own identity provider, such as Microsoft Entra ID, Okta, Auth0 or Keycloak. A machine client gets a token from the identity provider and sends it as `Authorization: Bearer <token>`. The Microgateway checks the token's signature and claims, looks up which App the client is bound to, and serves the request with that App's access, exactly as if the App's key had been sent.

Token authentication needs an Enterprise build and any Enterprise license. In the Community Edition its pages are hidden and its API routes answer 402.

It replaces the OAuth2 Client Credentials plugin, which is deprecated. To move from the plugin, see [Migrating from the OAuth2 Client Credentials plugin](./token-authentication-migration.md).

> **Where token authentication applies.** Tokens are checked by Microgateways managed by AI Studio (hub and spoke). AI Studio's embedded gateway, which serves Chat and the portal's direct calls, does not run token authentication: an endpoint with token authentication on answers 503 there, and is never served with App keys instead. The embedded gateway is soon to be deprecated.

> **Upgrade every Microgateway first.** An older Microgateway does not know token authentication: it keeps accepting App keys on an endpoint set to accept tokens only, and it refuses the tokens. Upgrade every Microgateway before you turn token authentication on for any endpoint.

## How it works

1. A full administrator adds a **token issuer** for the identity provider under **Settings > Token authentication**.
2. Token authentication is turned on for each endpoint that should accept tokens: an LLM, tool, data source, model router, semantic router or plugin with custom endpoints.
3. Each client is **bound to an App**, in the App's **OAuth client** section, by its issuer, tenant ID and client ID. A client belongs to one App, and an App has at most one client. With auto-provisioning on, a new client can get its App on its first request instead (see [Auto-provisioning and approval](#auto-provisioning-and-approval)).
4. On a request, the Microgateway validates the token, finds the client's App and checks that the App is active and holds the endpoint, as for an App key.

**A token gives exactly the access of its App.** Scopes, roles and other claims in the token do not narrow it. The permissions claim is only used to choose templates during auto-provisioning. To narrow what a client can reach, narrow its App. To treat two kinds of token differently, use two clients, each bound to its own App.

## Token issuers

Add issuers under **Settings > Token authentication > Issuers** (full administrators). Each issuer has:

| Field | Meaning |
|---|---|
| Name, Slug | The slug identifies the issuer in logs, metrics and traces. |
| Issuer URL | The token's `iss`, https. A trailing slash is ignored when matching. Accepts a secret reference (`$SECRET/NAME`). |
| JWKS URI | Where the signing keys are, https. Leave it empty to discover it from `<issuer>/.well-known/openid-configuration`. Accepts a secret reference. |
| Audience | The token's `aud` must contain it: the value your identity provider issues for the APIs behind AI Studio. Required unless **Accept tokens for any audience** is on. Two issuers can share an issuer URL and be told apart by audience. |
| Accept tokens for any audience | Lets the audience stay empty, so a token the identity provider issued for any of its services, not only for AI Studio, is accepted. Leave it off and set an audience unless the provider puts no usable `aud` in its tokens. Issuers saved without an audience before 2.4.0 have it on. |
| Tenant claim | The claim holding the client's tenant. Default `tid`. |
| Client ID claim | The claim holding the client's ID. Default `azp`. |
| Subject claim | Recorded as the request's on-behalf-of user, for audit only. Default `sub`. |
| Permissions claim | Used to match template mappings during auto-provisioning. Default `permissions`. A JSON array or a space-separated string. |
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

Bind the client with **Tenant ID** = the directory (tenant) ID and **Client ID** = the client application's Application (client) ID. The client gets a token from `https://login.microsoftonline.com/<tenant-id>/oauth2/v2.0/token` with `grant_type=client_credentials` and `scope=<API Application ID URI>/.default`.

Version 1 tokens have the issuer `https://sts.windows.net/<tenant-id>/`, the Application ID URI as audience and the client in `appid`. To accept them instead, use those values and set the client ID claim to `appid`.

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
| Permissions claim | `scope` (the granted scopes), or `permissions` when the API has **Enable RBAC** and **Add Permissions in the Access Token** turned on |

Auth0 tokens carry no tenant claim, so the issuer serves as the tenant: bind the client with **Tenant ID** = the issuer exactly as it appears in the token's `iss`, including the trailing slash, and **Client ID** = the Machine to Machine application's client ID. The acting agent is recorded as `azp` when present, else `client_id`.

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

- **A JWT** is checked by token authentication, which decides: an accepted token is served as its App, and a refused one gets a 401. Authentication plugins attached to the endpoint are not consulted.
- **Anything else** (an App key) is refused, unless **Accept App keys too** is on. Then it is authenticated as before, by App key or by the endpoint's authentication plugins.

The request body is never read for token authentication, so large requests authenticate as small ones do.

## Binding clients to Apps

The **OAuth client** section of App Create, Edit and Detail binds one client to the App: its **Issuer**, **Tenant ID** and **Client ID**, as the tokens carry them in the issuer's tenant and client ID claims. Editing it needs write permission on Apps. A client that another App already holds is refused, with a link to that App when you can read it.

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

A client stops being accepted when its App is deactivated or deleted, its App's key is deactivated, the App's owner is disabled or deleted, its binding is removed or changed, or its issuer is disabled or deleted. Connected Microgateways refuse it within about a second, as for App keys. A Microgateway that was disconnected catches up within one heartbeat (30 s) of reconnecting. Microgateways keep the last list of bound clients across restarts, so a revoked client stays refused from the first request after a restart.

## FIPS

Tokens signed with RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384 or ES512 are accepted; HMAC (`HS256` and the like) and `none` are always refused. In a [FIPS build](./fips.md), RSA keys must be at least 2048 bits.

## Troubleshooting

A refused token always gets a plain 401, with no detail for the caller. The Microgateway logs the reason in the `reason` field, never the token itself:

| Reason | Meaning |
|---|---|
| `missing_credential` | No bearer token. |
| `malformed_token` | Not a well-formed JWT. |
| `unknown_issuer` | No enabled issuer accepted by the endpoint matches the token's `iss`. |
| `bad_signature` | The signature does not verify, or the algorithm or key is not accepted. |
| `unknown_key` | No signing key matches the token's `kid` (keys are fetched again at most once every 5 minutes). |
| `wrong_audience` | The token's `aud` does not contain the issuer's audience. |
| `expired`, `not_yet_valid` | `exp` or `nbf`, after the clock leeway. |
| `claim_mismatch` | An additional claim does not match, or the tenant or client ID claim is missing. |
| `jwks_unavailable` | The keys could not be fetched and the cached ones are past their maximum stale time. |
| `issuer_unusable` | The issuer's configuration could not be used on this Microgateway, for example a secret reference that does not resolve. |
| `unknown_client` | The client is not bound to an App, and was not provisioned one. |
| `pending_approval` | The client's App is waiting for approval. |
| `app_inactive` | The client's App is inactive. |

The `aistudio_token_auth_refusals_total` metric counts refusals by reason and issuer, and the request's auth span carries `aistudio.auth.method`, `aistudio.auth.issuer` and `aistudio.auth.reason` (see [Observability](./observability.md)). An accepted request is recorded with auth method `token`, the token's subject as the on-behalf-of user and its actor (`act.sub`, else `azp`, else the client ID) as the acting agent.

A 503 means token authentication cannot run: on AI Studio's embedded gateway, or when the Microgateway cannot read the client's App.

## API

| Route | Who |
|---|---|
| `/api/v1/token-auth/issuers` (and `/{id}`, `POST /{id}/test`) | Full administrators |
| `/api/v1/token-auth/settings` | Full administrators |
| `/api/v1/token-auth/template-mappings` (and `/{id}`) | Full administrators |
| `GET /api/v1/token-auth/issuer-options` | Anyone who can set token authentication on some endpoint or App (names only) |
| `GET/PUT /api/v1/{llms,tools,datasources,model-routers,semantic-routers,plugins}/{id}/token-auth` | Read or write on that object type |
| `GET/PUT/DELETE /api/v1/apps/{id}/token-binding` | Read or write on Apps |
| `POST /api/v1/apps/{id}/token-binding/approve` | Publish on Apps |
| `POST /api/v1/apps/{id}/token-binding/reject` | Delete on Apps |
| `GET /api/v1/apps?token_approval=pending` | Apps awaiting approval |

See the API reference for the request and response bodies.
