---
section: upgrade
group: Console and management API
---
- **Check Dashboard MCP proxies that take an API key** (TAS-127). Proxies registered from AI Studio on a Dashboard connection by an earlier release can forward the client's Tyk key to their upstream. On a full-mode connection, the first sync after the upgrade fixes the proxies AI Studio created. Push a proxy created on the Dashboard once from AI Studio, or set `stripAuthorizationData` on it in the Dashboard. On a connection in another mode, set it in the Dashboard. See [Tyk Dashboard MCP Integration](docs/site/docs/tyk-mcp-integration.md#registering-a-proxy-from-ai-studio).
