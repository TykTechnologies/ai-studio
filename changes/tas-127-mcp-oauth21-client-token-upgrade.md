---
section: upgrade
group: Tyk MCP servers
---
- **An upstream that relies on the client's OAuth 2.1 token needs its own credential** (TAS-127). AI Studio keeps the client's token at the gateway. On full-mode connections, a sync sets this up on the OAuth 2.1 servers registered or submitted in AI Studio, up to 50 for each connection and sync. Administrators get a notification about them, and one about the servers a sync leaves alone, with the reason. Each names up to 20 servers; the audit trail records every change. Check what their upstreams need: use a static header other than `Authorization`, or basic authentication. To send the upstream the client's token as well, replace the request header `Connection: Authorization` on the Tyk Dashboard with another, such as `Connection: keep-alive`; AI Studio then refuses pushes of this server's definition. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
