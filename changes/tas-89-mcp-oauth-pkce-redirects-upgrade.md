---
section: upgrade
group: Console and management API
---
- **MCP OAuth clients must use PKCE and an accepted redirect URI** (TAS-89). AI Studio now refuses the following:
  - an authorization request without an `S256` `code_challenge`;
  - a token request without `code_verifier`;
  - a new registration whose redirect URI is plain `http` to a host other than `localhost`, `127.0.0.0/8` or `[::1]`, or uses `javascript:`, `data:` or `file:`.

  Current MCP clients (Claude Code, Cursor, VS Code, MCP Inspector) already send PKCE and register loopback or private-use redirect URIs. Clients registered before the upgrade keep their redirect URIs. An authorization code issued before the upgrade cannot be exchanged, so a client in the middle of signing in has to sign in again. To limit registration to known redirect hosts or schemes, set `OAUTH_REGISTRATION_POLICY=allowlist` with `OAUTH_REGISTRATION_REDIRECT_HOSTS` (see [MCP OAuth](docs/site/docs/mcp-oauth.md#limiting-registration-to-known-clients)).
