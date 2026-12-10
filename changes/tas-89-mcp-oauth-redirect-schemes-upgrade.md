---
section: upgrade
group: Console and management API
---
- **MCP OAuth clients with a short custom redirect scheme must be allowed** (TAS-89). A client whose redirect URI uses a private-use scheme that is not reverse-domain (`com.example.app:`) and is not `cursor:`, `vscode:` or `vscode-insiders:` is now refused:
  - at registration, with `invalid_redirect_uri`;
  - at authorize, for a client registered before the upgrade.

  Claude Code, Cursor, VS Code and MCP Inspector are not affected. To keep such a client, add its scheme to `OAUTH_EXTRA_REDIRECT_SCHEMES` (see [MCP OAuth](docs/site/docs/mcp-oauth.md#redirect-uris)). With `OAUTH_REGISTRATION_POLICY=allowlist`, such a scheme listed in `OAUTH_REGISTRATION_REDIRECT_HOSTS` (for example `zed:`) must also be in `OAUTH_EXTRA_REDIRECT_SCHEMES`, or AI Studio refuses to start.
