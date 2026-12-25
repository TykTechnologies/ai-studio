---
section: upgrade
group: Tyk MCP servers
---
- **Check the MCP servers behind your OAuth 2.1 proxies before you push a proxy** (TAS-127). A push from AI Studio sets the proxy up so that the client's token stays at the gateway, and says when it does so. If your MCP server relies on the client's token, give it a credential of its own first: a static header other than `Authorization`, or basic authentication. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
