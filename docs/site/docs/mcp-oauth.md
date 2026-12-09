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

This page is for people who build or configure such clients, and for administrators who want to limit which clients can register.

## The flow

1. **Discovery.** The client reads `/.well-known/oauth-authorization-server`. The metadata advertises the `authorization_code` grant, the `mcp` scope, PKCE method `S256`, and the client authentication methods `client_secret_post`, `client_secret_basic` and `none`.
2. **Registration.** The client registers through dynamic client registration (RFC 7591) at `/oauth/register_client`. Registration is open, as MCP clients expect, but the redirect URIs must pass the [redirect policy](#redirect-uris). A public client (`token_endpoint_auth_method: none`) gets no secret.
3. **Authorization.** The client sends the user to `/oauth/authorize` with `response_type=code`, its `client_id`, a registered `redirect_uri`, and a [PKCE](#pkce) `code_challenge` with `code_challenge_method=S256`. The user signs in to AI Studio if they are not signed in already.
4. **Consent.** The consent page shows the client's name, where the access will be sent (see [the consent page](#the-consent-page)), and the user's Apps that have at least one tool with MCP access. The user picks the App the client may use.
5. **Token.** The client posts the code with its `code_verifier` to `/oauth/token`. A code can be exchanged once, within 10 minutes.

## Resource metadata and the SSE endpoint

- **Protected resource metadata.** `/.well-known/oauth-protected-resource`, and the `resource_metadata_uri` in a `401`'s `WWW-Authenticate` header, name the resource from configuration: `PROXY_OAUTH_METADATA_URL`, or `PROXY_URL`. From 2.4 they never use the request's `Host` or `X-Forwarded-Proto`, which the caller chooses; with neither setting usable the metadata endpoint answers `500` and names `PROXY_URL`. Set `PROXY_URL` to the address your MCP clients reach.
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
| A private-use scheme (RFC 8252) | yes | `cursor://anysphere.cursor-retrieval/oauth/callback`, `com.example.app:/oauth2redirect` |
| `http` on any other host | no | `http://client.example.com/callback` |
| `javascript:`, `data:`, `file:`, `vbscript:`, `blob:`, `about:`, `filesystem:`, `view-source:`, `jar:` | no | |
| Schemes a browser or website handles: `web+…`, `ws:`, `wss:`, `ftp:`, `intent:`, `mailto:` | no | |
| A URI with user information (`https://good.example.com@evil.example.com/`) | no | |
| A relative URI, or one with a fragment (`#…`) or a comma | no | |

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

A redirect URI must still pass the rules in the table. AI Studio refuses to start when `OAUTH_REGISTRATION_POLICY` is set to anything other than `open` or `allowlist`, or when it is `allowlist` with an empty host list. The allowlist is checked at registration, at authorize and at the token endpoint, so turning it on also stops registered clients whose redirect URIs it does not list.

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
