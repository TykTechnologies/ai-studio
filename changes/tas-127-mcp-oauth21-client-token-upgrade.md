---
section: upgrade
group: Tyk MCP servers
---
- **Give the MCP server behind an OAuth 2.1 proxy its own credential before you push the proxy** (TAS-127). After a push from AI Studio, the MCP server no longer gets the client's token. The push says when it makes this change. If the server needs a credential, use a static header other than `Authorization`, basic authentication or token exchange. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
