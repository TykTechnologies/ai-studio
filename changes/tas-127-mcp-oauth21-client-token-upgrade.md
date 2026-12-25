---
section: upgrade
group: Tyk MCP servers
---
- **An upstream that relies on the client's OAuth 2.1 token needs its own credential** (TAS-127). AI Studio keeps the client's token at the gateway. On full-mode connections, a sync sets this up on the OAuth 2.1 servers registered or submitted in AI Studio, and administrators get a notification that names them. Check what their upstreams need: use a static header other than `Authorization`, or basic authentication. To keep sending the token, set another `Connection` request header, such as `Connection: keep-alive`, on the Tyk Dashboard. See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
