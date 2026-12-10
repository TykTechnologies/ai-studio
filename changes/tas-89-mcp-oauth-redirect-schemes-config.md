---
section: config
group: Console and management API
---
- **`OAUTH_EXTRA_REDIRECT_SCHEMES`** (TAS-89). Comma-separated private-use redirect schemes that MCP OAuth registration accepts in addition to reverse-domain schemes and `cursor`, `vscode` and `vscode-insiders`. An entry that is not a URI scheme, or is `http`, `https`, a `web+` scheme or an always-refused scheme such as `javascript`, stops AI Studio from starting. See [Configuration](docs/site/docs/configuration.md#mcp-oauth-client-registration).
