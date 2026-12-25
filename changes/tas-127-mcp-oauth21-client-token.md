---
section: security
group: Tyk MCP servers
---
- **OAuth 2.1 MCP proxies keep the client's token at the gateway** (TAS-127). AI Studio sets a request header on the proxies it registers or pushes, and a sync sets it on the servers registered or submitted in AI Studio that lack it, so that Tyk leaves the token out of the request to the MCP server. It refuses header settings that would undo this, and a static upstream credential in the `Authorization` header. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
