---
section: config
group: Console and management API
---
- **`OAUTH_REGISTRATION_POLICY` and `OAUTH_REGISTRATION_REDIRECT_HOSTS`** (TAS-89). `allowlist` limits MCP OAuth client registration to redirect URIs on the listed hosts (any port) or private-use schemes (`cursor:`). The default is `open`. An invalid value stops AI Studio from starting. See [Configuration](docs/site/docs/configuration.md#mcp-oauth-client-registration).
