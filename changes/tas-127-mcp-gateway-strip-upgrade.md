---
section: upgrade
group: Tyk MCP servers
---
- **A sync can write to your Tyk Gateway nodes** (TAS-127). On full-mode Tyk Gateway connections, a sync sets `stripAuthorizationData` on API key proxies that AI Studio registered, if it is missing. The audit trail records it. Registration overrides cannot change this setting. See [Tyk Gateway MCP servers](docs/site/docs/tyk-oss-gateway-mcp.md#registration).
