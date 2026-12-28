---
section: fixes
group: Tyk MCP servers
---
- **OAuth 2.1 MCP proxies accept tokens from your authorization server** (TAS-125). Proxies registered from AI Studio had no token validation, so Tyk refused every external token. AI Studio now sets it up from the authorization server's metadata. It refuses servers that issue opaque tokens or publish HMAC keys. On Tyk Gateway (open source) connections, where OAuth 2.1 never worked, it is no longer offered. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
