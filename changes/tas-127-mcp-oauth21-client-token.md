---
section: new
group: Tyk MCP servers
---
### Client tokens stay at the gateway on OAuth 2.1 MCP servers

AI Studio sets a request header on the OAuth 2.1 proxies it registers or pushes, so that Tyk leaves the client's token out of the request to the MCP server. On full-mode connections, a sync sets it on the servers registered or submitted in AI Studio that lack it, and administrators get a notification that names up to 20 of them; the audit trail records every one. AI Studio refuses header settings that would undo this, and a static upstream credential in the `Authorization` header (TAS-127). See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
