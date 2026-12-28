---
section: upgrade
group: Tyk MCP servers
---
- **The first sync can write to your Tyk Dashboard** (TAS-125). On full-mode connections, a sync adds token validation to OAuth 2.1 proxies that AI Studio registered, and creates an access policy for each. The audit trail records every change. If a proxy's authorization server is on an internal address, name its host in `TYK_MCP_ALLOWED_HOSTS`; the sync run shows an error until then. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
