---
section: upgrade
group: Console and management API
---
- **Push Dashboard MCP proxies registered before 2.4 once** (TAS-127). API key proxies registered on a Dashboard connection by an earlier release keep forwarding the client's Tyk key to their upstream until they are pushed from AI Studio: open each in Context management → MCP servers and choose **Push to the Dashboard** without changing the definition (pushing needs a full-mode connection; otherwise set `stripAuthorizationData` on the proxy in the Dashboard). Syncs do not change them. See [Tyk Dashboard MCP Integration](docs/site/docs/tyk-mcp-integration.md#registering-a-proxy-from-ai-studio).
