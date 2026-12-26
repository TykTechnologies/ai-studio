---
title: "MCP OAuth"
weight: 31
# bookFlatSection: false
# bookToc: true
# bookHidden: false
# bookCollapseSection: false
# bookComments: false
# bookSearchExclude: false
---

# MCP OAuth

MCP clients such as Claude Code, Cursor, VS Code and MCP Inspector can connect to a tool's MCP endpoint (`/tools/{slug}/mcp`, see [Tools](./tools.md#access-methods)) by signing the user in with OAuth instead of using a pasted App credential. AI Studio is the authorization server. The client finds it through `/.well-known/oauth-authorization-server`, registers itself, sends the user to a consent page and exchanges the code it gets back for a token.

Coding tools can also sign in to call models. That is a separate sign-in: see [Sign In from Coding Tools](./coding-agent-sign-in.md).

This page is for people who build or configure such clients, and for administrators who want to limit which clients can register.

## The flow

1. **Discovery.** A request without a token gets `401` with `WWW-Authenticate: Bearer realm="MCPResources", resource_metadata="…"`, which names the [protected resource metadata](#resource-metadata-and-the-sse-endpoint). Its `authorization_servers` lists AI Studio's issuer, and the client reads the issuer's `/.well-known/oauth-authorization-server` (RFC 8414). The metadata advertises the `authorization_code` and `refresh_token` grants (in the Enterprise Edition also the grant for [ID-JAGs](#tokens-from-your-identity-provider-id-jag-enterprise)), the `mcp` scope, PKCE method `S256`, and the client authentication methods `client_secret_post`, `client_secret_basic` and `none` (in the Enterprise Edition also `private_key_jwt`, for clients with a [metadata URL](#clients-that-sign-with-a-key-enterprise)).
2. **Registration.** A client that has a [metadata URL](#client-metadata-urls) skips this step. Any other registers through dynamic client registration (RFC 7591) at `/oauth/register_client`. Registration is open, as MCP clients expect, but the redirect URIs must pass the [redirect policy](#redirect-uris). A public client (`token_endpoint_auth_method: none`) gets no secret.
3. **Authorization.** The client sends the user to `/oauth/authorize` with `response_type=code`, its `client_id`, a registered `redirect_uri`, and a [PKCE](#pkce) `code_challenge` with `code_challenge_method=S256`. The user signs in to AI Studio if they are not signed in already, and then [comes back to this request](./sso.md#the-page-after-signing-in).
4. **Consent.** The consent page shows the client's name, where the access will be sent (see [the consent page](#the-consent-page)), and the user's Apps that have at least one tool with MCP access. The user picks the App the client may use.
5. **Token.** The client posts the code with its `code_verifier` to `/oauth/token`. A code can be exchanged once, within 10 minutes. The answer is a short-lived access token and a refresh token (see [Tokens](#tokens)).
6. **Refresh.** Before the access token expires, the client exchanges the refresh token for new tokens (see [Refreshing](#refreshing)).

With debug logging on, AI Studio logs each request's path and query. The values of `code`, `code_challenge`, `code_verifier` and `state` are logged as `REDACTED`. So is the value of any query parameter whose name contains `token`, `secret`, `password`, `passwd`, `key`, `signature`, `credential` or `auth`, on every route, which covers `client_secret`, `refresh_token`, `access_token` and the password-reset and email-verification `token`. A query that cannot be parsed is logged as `?REDACTED`.

## Resource metadata and the SSE endpoint

- **Protected resource metadata.** `/.well-known/oauth-protected-resource`, and the `resource_metadata` in a `401`'s `WWW-Authenticate` header (RFC 9728), name the resource from configuration: `PROXY_OAUTH_METADATA_URL`, or `PROXY_URL`. From 2.4 they never use the request's `Host` or `X-Forwarded-Proto`, which the caller chooses. With neither set, the gateway falls back to `http://localhost:9090` (and logs a warning at start). With a value set but not a usable absolute URL, the metadata endpoint answers `500` and names `PROXY_URL`. Set `PROXY_URL` to the address your MCP clients reach.
- **Authorization server.** The metadata's `authorization_servers` lists one issuer, `AUTH_SERVER_URL` (by default `SITE_URL`) exactly as the authorization server metadata states it in `issuer`. MCP clients build the metadata URL from it: `/.well-known/oauth-authorization-server` on the issuer's host, followed by the issuer's path. Before 2.4 the list held that metadata URL itself, so clients such as the MCP TypeScript SDK appended the well-known path a second time and failed discovery. Under a base path, see [Serving under a path prefix](./configuration.md#serving-under-a-path-prefix).
- **SSE endpoint.** A tool's legacy SSE transport (`/tools/{slug}/mcp/sse`) tells the client where to post messages with a relative URL, `/tools/{slug}/mcp/message?sessionId=…`, which the client resolves against the URL it connected to. Before 2.4 it was an absolute URL built from the `Host` of the first request to reach the tool after a gateway start or tool change, and every later client was given the same one. The Streamable HTTP transport (`/tools/{slug}/mcp`) is unchanged.

## PKCE

PKCE with `S256` is required:

- `/oauth/authorize` refuses a request without `code_challenge`, or with any `code_challenge_method` other than `S256`, with `invalid_request`. A missing method counts as `plain` (RFC 7636), so it is refused too. The challenge must be 43 to 128 characters of `A-Z a-z 0-9 - . _ ~`; an S256 challenge is always 43.
- `/oauth/token` answers `invalid_grant` when `code_verifier` is missing, when it does not hash to the challenge, or when the code was not issued with an S256 challenge.

Every current MCP client sends PKCE, as the MCP authorization specification requires.

## Redirect URIs

The redirect URI is where the authorization code is sent, so registration accepts only these:

| Redirect URI | Accepted | Example |
|---|---|---|
| `https` with a host | yes | `https://client.example.com/oauth/callback` |
| `http` on a loopback host: `localhost`, `127.0.0.0/8` or `[::1]`, any port | yes | `http://127.0.0.1:33418/callback` |
| A private-use scheme in reverse-domain form (RFC 8252 section 7.1) | yes | `com.example.app:/oauth2redirect` |
| The private-use schemes of known MCP clients: `cursor:`, `vscode:`, `vscode-insiders:` | yes | `cursor://anysphere.cursor-retrieval/oauth/callback` |
| A private-use scheme listed in `OAUTH_EXTRA_REDIRECT_SCHEMES` | yes | |
| Any other private-use scheme | no | `chrome-extension://…`, `myapp:/callback` |
| `http` on any other host | no | `http://client.example.com/callback` |
| `javascript:`, `data:`, `file:`, `vbscript:`, `blob:`, `about:`, `filesystem:`, `view-source:`, `jar:` | no | |
| Schemes a browser or website handles: `web+…`, `ws:`, `wss:`, `ftp:`, `intent:`, `mailto:` | no | |
| A URI with user information (`https://good.example.com@evil.example.com/`) | no | |
| A relative URI, or one with a fragment (`#…`) or a comma | no | |

Scheme names are case-insensitive (RFC 3986), so `Cursor:` is the same scheme as `cursor:`.

A private-use scheme is handled by whichever installed application claims it, so a short scheme such as `myapp:` could be claimed by another application on the user's machine. To accept a client that uses such a scheme, list it in `OAUTH_EXTRA_REDIRECT_SCHEMES`, separated by commas, with or without the trailing colon:

```bash
OAUTH_EXTRA_REDIRECT_SCHEMES=myapp,otherapp:
```

The rows marked "no" in the table still apply to listed schemes. AI Studio refuses to start when the list holds something that is not a URI scheme, `http`, `https`, a `web+` scheme or one of the schemes the table always refuses.

A refused registration gets `400` with the RFC 7591 error `invalid_redirect_uri` and a description naming the URI and the rule it broke. At authorize, the `redirect_uri` must match a registered one exactly.

The same rules apply to clients registered before 2.4.0. When such a client uses a redirect URI the rules refuse, `/oauth/authorize` answers `400 invalid_request` without redirecting, and the description asks to re-register the client. `/oauth/token` answers `invalid_grant` for it. Re-register the client with an accepted redirect URI.

### Limiting registration to known clients

To accept only the clients you expect, set `OAUTH_REGISTRATION_POLICY=allowlist` and list the allowed redirect targets in `OAUTH_REGISTRATION_REDIRECT_HOSTS`, separated by commas:

- a host name matches `http` and `https` redirect URIs on that host, on any port (`client.example.com`, `localhost`, `127.0.0.1`);
- a scheme with a trailing colon matches private-use redirect URIs with that scheme (`cursor:`, `vscode:`).

```bash
OAUTH_REGISTRATION_POLICY=allowlist
OAUTH_REGISTRATION_REDIRECT_HOSTS=localhost,127.0.0.1,cursor:,vscode:
```

A redirect URI must still pass the rules in the table, so a listed scheme that is not reverse-domain or built in must also be in `OAUTH_EXTRA_REDIRECT_SCHEMES`; AI Studio refuses to start otherwise and names that variable. AI Studio also refuses to start when `OAUTH_REGISTRATION_POLICY` is set to anything other than `open` or `allowlist`, or when it is `allowlist` with an empty host list. The allowlist is checked at registration, at authorize and at the token endpoint, so turning it on also stops registered clients whose redirect URIs it does not list.

## The consent page

Below the requested permissions, the consent page says where the access goes on approval: the redirect host in bold, followed by the full redirect URI. It adds a warning when the target is:

- **a loopback address**, because any program on the user's computer listening on that port receives the access;
- **a private-use scheme**, because any installed application can claim the scheme;
- **a sign-in started before the upgrade** whose redirect URI the policy now refuses (this lasts at most 15 minutes).

Users should allow access only when they started the sign-in themselves, from the application whose name is shown.

## Client authentication at the token endpoint

A confidential client authenticates with its secret in one of two ways:

- `client_secret_post`: `client_id` and `client_secret` in the form body;
- `client_secret_basic`: an `Authorization: Basic` header holding the form-urlencoded client ID and secret (RFC 6749 section 2.3.1). `client_id` may be repeated in the body, but it must match.

A request that uses both methods gets `invalid_request`. A public client sends only `client_id` and relies on PKCE.

From 2.4 the token endpoint holds a client to what it registered:

- **Public or confidential, as registered.** A client registered with `token_endpoint_auth_method: none` is public: it must not send a secret. A client registered with `client_secret_basic` or `client_secret_post` is confidential: it must authenticate with its secret, and may use either secret method, whichever of the two it registered. Some clients, such as the MCP TypeScript SDK, register one method and send the other. When registration names no method, AI Studio stores `client_secret_basic` (RFC 7591 section 2). A secret that is wrong or missing, or sent by a public client, gets `401 invalid_client`.
- **The registered grant types only.** Registration stores `grant_types`. When the request names none, AI Studio stores `authorization_code` and `refresh_token`. A client that registered only `authorization_code` gets `400 unauthorized_client` when it tries to refresh.
- **Registration checks both.** An unknown method or grant type gets `400 invalid_client_metadata`. So does `grant_types` without `authorization_code`, unless it names the [ID-JAG grant](#tokens-from-your-identity-provider-id-jag-enterprise). The registration response returns the stored values.
- **Basic failures are challenged.** When a client authenticated with an `Authorization: Basic` header and failed, the `401 invalid_client` answer carries `WWW-Authenticate: Basic realm="oauth"` (RFC 6749 section 5.2).

Clients registered before 2.4 have no stored method or grant types, and keep working as before: either secret method, and both grants.

## Tokens

From 2.4.0 the token endpoint issues tokens of its own. Before 2.4.0 it returned the selected App's API key as the access token, with no expiry, and that key worked on every route the App could reach, not only the tool's MCP endpoint.

A token response looks like this:

```json
{
  "access_token": "mcpat_…",
  "token_type": "Bearer",
  "expires_in": 3600,
  "refresh_token": "mcprt_…",
  "scope": "mcp"
}
```

- **Access token** (`mcpat_` followed by 64 hex characters). It is valid for `OAUTH_ACCESS_TOKEN_TTL` (default `1h`), and `expires_in` gives that lifetime in seconds. It is bound to the client, the user who consented and the App they picked. It works only on the MCP endpoints (`/tools/{slug}/mcp`, `/tools/{slug}/mcp/sse` and `/tools/{slug}/mcp/message`) of the App's tools that have MCP access. The REST tool route `/tools/{slug}`, and the LLM, datasource and `/ai` routes, refuse it with `401`, as they do an expired token.
- **Refresh token** (`mcprt_` followed by 64 hex characters). It is valid for `OAUTH_REFRESH_TOKEN_TTL` (default `720h`, 30 days) and can be used once.

AI Studio stores only the SHA-256 hash of each token. Both lifetimes are set in [Configuration](./configuration.md#mcp-oauth-tokens). The response carries `Cache-Control: no-store`.

## Refreshing

The client posts `grant_type=refresh_token` with the `refresh_token` to `/oauth/token`. It authenticates the same way as for the code exchange: a confidential client sends its secret, and a public client sends only its `client_id`. No PKCE values are sent.

The answer has the same shape as the first one: a new access token and a new refresh token, each with a full lifetime. The refresh token that was sent is now used and cannot be exchanged again. The previous access token is not revoked; it stays valid until it expires.

A refresh is refused with `invalid_grant` when:

- the refresh token is unknown or expired;
- it was issued to another client (the token is left as it was);
- the user who consented has been disabled;
- the App has been deactivated, its credential deactivated, or it no longer belongs to that user;
- a [coding tool](./coding-agent-sign-in.md)'s sign-in is older than `OAUTH_SIGN_IN_MAX_LIFETIME` (30 days by default), or the user is no longer a member of the project it is for;
- it was already used (see below).

The user then has to sign in again, except after a used token of [Claude Code's sign-in client](#claude-code-s-sign-in-client).

## Reuse and revocation

A refresh token or an authorization code that is presented a second time may have been stolen. AI Studio then revokes the whole token family, which is everything issued from the same sign-in:

- **A used refresh token presented again** gets `invalid_grant` and revokes every refresh token and access token of its family, including those issued by the refresh that used it first (RFC 6819 section 5.2.2.3). Claude Code's sign-in client is [an exception](#claude-code-s-sign-in-client).
- **A used authorization code presented again** gets `invalid_grant` and revokes the tokens it was exchanged for, and everything refreshed from them.

In the Enterprise Edition, the audit trail records this once for each revoked sign-in, as **OAuth Token Reuse**, with the endpoint that was used.

Revoked access tokens stop working at once, on AI Studio and on [edges](#edges). The client's user has to sign in again.

AI Studio also revokes tokens when the access they rest on ends:

- **The App's key is deactivated, regenerated or deleted.** This includes a member App's key rotated or suspended by its project. All tokens issued for that App are revoked. Activating the key again does not bring them back: the user signs in again.
- **The App is deactivated or deleted.** All tokens issued for that App are revoked. Activating the App again does not bring them back.
- **The user is disabled or deleted.** All tokens issued to that user are revoked.

On edges these tokens stop working when the `oauth.tokens.revoked` event arrives, normally within a second or two. An edge that misses the event drops them at its next configuration snapshot, or when they expire (`OAUTH_ACCESS_TOKEN_TTL`, 1 hour by default), whichever comes first.

**Two concurrent refreshes with the same refresh token count as reuse.** This paragraph is about every client except Claude Code's sign-in client, which has [rules of its own](#claude-code-s-sign-in-client). Exactly one of them succeeds. The other is refused and revokes the family, including the tokens the first one just received, so the client has to sign in again. This is the standard reuse detection, not a fault. A client that refreshes from several threads or processes must serialize its refreshes and share the result.

### Claude Code's sign-in client

The sessions of Claude Code on a machine share one sign-in, and each keeps its tokens in memory. So an idle session often presents a refresh token that another session has used. For the client on **Settings > Coding agent sign-in** that belongs to Claude Code, AI Studio therefore does this:

1. The used refresh token gets `invalid_grant`, and nothing is issued for it. The token family stays, and its access tokens work until they expire. AI Studio remembers when it refused the token.
2. If the same user signs in again with this client within 72 hours of the latest refusal, the family is revoked, with everything issued from it, on edges too. The user's other families stay.
3. Each family revoked in this way can be replaced once: the user's next sign-in with this client within 14 days revokes nothing. Otherwise a user's machines would sign each other out in turn. A family that could no longer be renewed is revoked too, but gives no replacement.

The client ID is public, so the rule applies to every program that signs in with it. A used authorization code still revokes its family at once, and so does everything listed above, such as a disabled user. The 72 hours and the 14 days cannot be changed.

In the Enterprise Edition, the audit trail shows:

| Action | Meaning |
|---|---|
| **OAuth Token Refused** | A used refresh token was refused, and the sign-in stays. One entry for each token. This is normal when several sessions run side by side, and by itself no sign of a problem |
| **OAuth Sign-In Revoked** | The user signed in again within 72 hours, and this earlier sign-in was revoked. `refused_at` is the time of the refusal, `new_sign_in` the sign-in that caused it. `replacement_until` is the time until which it can be replaced, and is missing if it can't be |
| **OAuth Sign-In Kept** | The user signed in again within 72 hours, but this earlier sign-in stays, because the new one (`new_sign_in`) replaces a revoked one (`replaced_sign_in`) |

`sign_in` in the details is the same in all entries about one sign-in, and `new_sign_in` and `replaced_sign_in` use the same IDs. If a refusal looks suspicious, for example from an unknown address, end the sign-in by hand: [If a token may have been stolen](./coding-agent-sign-in.md#if-a-token-may-have-been-stolen) has the steps and the limits of this rule. [Several Claude Code sessions on one sign-in](./coding-agent-sign-in.md#several-claude-code-sessions-on-one-sign-in) explains this for users, and [End a sign-in](./coding-agent-sign-in.md#end-a-sign-in) how to end one at once.

## Edges

A Microgateway learns about access tokens through its configuration snapshot, which only carries the tokens that existed when it was sent. When it is presented an `mcpat_` token it does not hold, it looks the token up on AI Studio by its hash (the `ValidateAccessToken` call; the token itself is never sent). A valid token is stored on the edge with its App and OAuth client, and the request that presented it is served. So a newly issued token works on an edge from its first request.

Set `AUTH_SERVER_URL` on each edge to AI Studio's issuer (its `SITE_URL`, or `AUTH_SERVER_URL` if you set one there), and `PROXY_URL` to the edge's own address. The edge's protected resource metadata names the edge as the resource and AI Studio as the authorization server: clients sign in on AI Studio and present the token to the edge. An edge without `AUTH_SERVER_URL` advertises `SITE_URL`, or `http://localhost:3000` when that is not set either, and MCP clients then fail discovery.

- A token AI Studio does not know, or one that is expired, revoked or belongs to an App outside the edge's namespace, is refused. The edge remembers that answer for 30 seconds, so repeating a bad token does not reach AI Studio again.
- A token whose user is disabled, or whose App is inactive, is refused and not remembered.
- When AI Studio cannot be reached, or does not support the lookup, the edge refuses the token (fails closed) and does not remember the answer.

When AI Studio revokes a token family, it sends the `oauth.tokens.revoked` event to the edges, and they delete those tokens at once. The event can only delete tokens on an edge, never add or extend one. An edge that misses it, for example because it was disconnected, drops the tokens at its next snapshot, or when they expire.

## Tokens from your identity provider: ID-JAG (Enterprise)

With an ID-JAG (Identity Assertion JWT Authorization Grant), an MCP client gets an AI Studio token without the consent page. The user signs in at your identity provider, which decides whether this client may act for them at AI Studio. If so, it issues a signed assertion, and the client exchanges that for a token. This follows the MCP Enterprise-Managed Authorization extension.

The token belongs to an [agent](./agent-identity.md#agents), acting for the person the assertion names:

- the agent's App, budget and limits apply;
- it reaches only [what both the agent and the user may reach](./agent-identity.md#what-an-agent-may-reach-for-a-user);
- the user is recorded as a verified subject.

### Set it up

1. **Trust the issuer.** Under **Settings > Token authentication > Issuers**, open the identity provider and turn on **Accept ID-JAGs at AI Studio's OAuth server**. It is off by default.
2. **Register the client** at `/oauth/register_client` with the grant type `urn:ietf:params:oauth:grant-type:jwt-bearer`, alone or next to `authorization_code`. It must be a confidential client, and `redirect_uris` is required even if it uses only this grant. Registering alone gives it no access.
3. **Bind the client to an agent.** On the agent's page, add an **OAuth client** [binding](./agent-identity.md#identity-bindings). A client that registered itself has no owner, so only an admin can bind it.
4. **Make sure the person has an AI Studio user**, [linked by hand or created on first use](./token-authentication.md#linking-people-to-users). With **Create a user on first request** on, the user is created during the exchange.

### Exchange the assertion

```bash
curl -X POST https://studio.example.com/oauth/token \
  -u "$CLIENT_ID:$CLIENT_SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer \
  --data-urlencode "assertion=$ID_JAG"
```

The assertion must:

- have the type (`typ`) `oauth-id-jag+jwt`, so an access or ID token is never accepted as one;
- be signed by the issuer, and not be expired;
- have AI Studio's issuer (`AUTH_SERVER_URL`) in `aud`;
- carry any additional claims the issuer entry requires;
- name the authenticated client in `client_id`, and the person in the issuer's subject claim.

The answer is an access token without a refresh token. It is valid for `OAUTH_ACCESS_TOKEN_TTL`, and never longer than the assertion. For a new one, the client presents a new assertion. The scope is the assertion's, or `mcp` when it names none. The client can ask for less with `scope`, but not for more.

| Answer | Why |
|---|---|
| `400 unauthorized_client` | The client is public, did not register the grant, is not bound to an agent, or the agent's App is inactive. |
| `403 agent_suspended` | The agent is suspended or revoked. |
| `400 invalid_grant` | The assertion is not valid here, was issued to another client, has expired, or its person has no active AI Studio user. The AI Studio log gives the reason. |
| `400 invalid_scope` | More scope than the assertion grants, or a scope AI Studio does not issue for it. |
| `503 temporarily_unavailable` | The assertion could not be checked, for example because the issuer's keys could not be fetched. Try again. |

### Where the token works

Hub-managed Microgateways accept it on the MCP endpoints of the agent's tools, for as long as the client stays bound to that agent. AI Studio's embedded gateway refuses it. Upgrade Microgateways first: an older one does not know these tokens and generally refuses them.

## Client metadata URLs

A client can also identify itself with a Client ID Metadata Document (CIMD) instead of registering. Its `client_id` is an `https` URL, and the JSON document at that URL is its metadata. This follows MCP authorization 2026-07-28. AI Studio advertises it with `client_id_metadata_document_supported` in its authorization server metadata. Dynamic registration stays available.

```json
{
  "client_id": "https://client.example.com/oauth/metadata.json",
  "client_name": "Example Client",
  "redirect_uris": ["http://127.0.0.1:33418/callback"],
  "token_endpoint_auth_method": "none"
}
```

AI Studio fetches the document when a signed-in user opens the authorization request. The rest of the [flow](#the-flow) is the same, with PKCE and the consent page. The consent page also names the host that serves the document, because the client name is whatever the document says.

**The document:**

- `client_id` must be the exact URL it is served from, at most 255 characters, with a path and without a fragment.
- `client_name` and `redirect_uris` are required. The redirect URIs must pass the [redirect policy](#redirect-uris), including the allowlist.
- `token_endpoint_auth_method` is `none` (a public client, the default) or `private_key_jwt` (Enterprise). A document with a `client_secret` is refused.
- `grant_types`, when present, must include `authorization_code`. Only `authorization_code` and `refresh_token` are used, so such a client cannot use [ID-JAGs](#tokens-from-your-identity-provider-id-jag-enterprise).
- It must be served with status 200 and the content type `application/json` or `application/*+json`, be at most 64 KiB, and arrive within 5 seconds. Redirects are not followed.

AI Studio refuses documents on internal addresses unless `ALLOW_INTERNAL_NETWORK_ACCESS=true`. When a fetch fails, the user sees only that it failed. The reason is in AI Studio's log. One user can cause at most 20 fetches in 15 minutes.

A document is used for up to an hour, then the next authorization request fetches it again. If that fails, the authorization is refused.

### Clients that sign with a key (Enterprise)

A client with `private_key_jwt` has no secret. It authenticates at the token and revocation endpoints with a signed JWT (RFC 7523), sent as `client_assertion`, with `client_assertion_type` set to `urn:ietf:params:oauth:client-assertion-type:jwt-bearer`. Its document lists the public keys in `jwks` or names a `jwks_uri` (`https`), not both.

The assertion must:

- be signed with an RS, PS or ES algorithm (256, 384 or 512);
- have the client's URL in both `iss` and `sub`;
- name AI Studio's issuer or token endpoint in `aud`, and nothing else;
- have an `exp` at most 10 minutes ahead;
- have a `jti`. Each assertion works once.

**Keys are cached for up to an hour**, whether the document lists them or names a `jwks_uri`:

- **A removed key** can go on working for up to an hour. It can be up to two hours if the document or the `jwks_uri` can't be read at that time. A key list without a usable key counts as unreadable.
- **After two hours without a good read**, the token and revocation endpoints answer `503 temporarily_unavailable` until the keys can be read again.
- **A new key** behind a `jwks_uri` is found when the client first signs with it. AI Studio looks at most once every 5 minutes, and until then the answer can be 503. A new key in the document's own `jwks` is picked up at the client's next authorization request, once the stored document is an hour old. So publish a new key before you use it, and keep the old one for a while. To change keys without a new sign-in, use a `jwks_uri`.

The signing keys of your identity providers are not affected. They keep the [cache time](./token-authentication.md) of their issuer.

## Upgrading to 2.4.0

- **Rotate the App keys that were handed out through OAuth.** Before 2.4.0, a client that signed in through MCP OAuth received the selected App's API key, which never expires and works on the App's LLM, datasource and tool routes. MCP clients keep that key until they sign in again. Rotate the key of every App that users picked on the consent page. The clients then get `401` and sign in again, and from then on they hold `mcpat_` tokens.
- **Upgrade edges with AI Studio.** An edge older than 2.4.0 cannot look up a token issued after its last snapshot, so it refuses new tokens until the next snapshot reaches it. Its configuration checksum does not cover tokens, so it does not show as Stale. It also ignores `oauth.tokens.revoked`, so it accepts a revoked token until its next snapshot or until the token expires.
- **The `401` challenge parameter is now `resource_metadata`.** It was `resource_metadata_uri`, which RFC 9728 does not define; MCP clients look for `resource_metadata`.
- **Set `AUTH_SERVER_URL` on edges** that serve MCP tools, to AI Studio's issuer (see [Edges](#edges)).
- **Clients must use the refresh token.** Access tokens now expire after `OAUTH_ACCESS_TOKEN_TTL`. MCP clients that follow the MCP authorization specification refresh on their own. With a client that does not, the user signs in again each time the access token expires.
