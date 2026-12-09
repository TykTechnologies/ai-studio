---
section: upgrade
group: Console and management API
---
- **MCP OAuth clients must use PKCE and an accepted redirect URI** (TAS-89). AI Studio now refuses the following:
  - an authorization request without an `S256` `code_challenge`;
  - a token request without `code_verifier`;
  - a redirect URI that is plain `http` to a host other than `localhost`, `127.0.0.0/8` or `[::1]`, or uses `javascript:`, `data:`, `file:`, a `web+` scheme or user information (`user@host`). This applies at registration and also at authorize and token for clients registered before the upgrade.

  Current MCP clients (Claude Code, Cursor, VS Code, MCP Inspector) already send PKCE and register loopback or private-use redirect URIs. A client registered earlier with a refused redirect URI gets `invalid_request` at authorize: re-register it with an `https`, loopback or private-use redirect URI. An authorization code issued before the upgrade cannot be exchanged, so a client in the middle of signing in has to sign in again. To limit registration to known redirect hosts or schemes, set `OAUTH_REGISTRATION_POLICY=allowlist` with `OAUTH_REGISTRATION_REDIRECT_HOSTS` (see [MCP OAuth](docs/site/docs/mcp-oauth.md#limiting-registration-to-known-clients)).
