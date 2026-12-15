---
section: security
group: Console and management API
---
- **Dashboard MCP proxies no longer forward the client's Tyk key upstream** (TAS-127). AI Studio set `stripAuthorizationData` only on API key proxies on Tyk Gateway connections, so a proxy on a Dashboard connection could pass the client's Tyk key to the upstream MCP server. Every API key proxy AI Studio registers now sets it, and every push from AI Studio sets it again, whatever the edited definition or the connection's API template says. See [Tyk Dashboard MCP Integration](docs/site/docs/tyk-mcp-integration.md#registering-a-proxy-from-ai-studio).
