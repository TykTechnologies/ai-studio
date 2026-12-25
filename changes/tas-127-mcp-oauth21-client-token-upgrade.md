---
section: upgrade
group: Tyk MCP servers
---
- **OAuth 2.1 proxies need their own upstream credential, if the MCP server asks for one** (TAS-127). AI Studio keeps the client's token at the gateway. Use a static header other than `Authorization`, or basic authentication. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
