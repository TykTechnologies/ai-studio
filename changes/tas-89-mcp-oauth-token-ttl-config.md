---
section: config
group: Console and management API
---
- **`OAUTH_ACCESS_TOKEN_TTL` and `OAUTH_REFRESH_TOKEN_TTL`** (TAS-89). These set how long MCP OAuth access tokens (default `1h`) and refresh tokens (default `720h`) are valid. A value that is not a positive duration stops AI Studio from starting. See [Configuration](docs/site/docs/configuration.md#mcp-oauth-tokens).
