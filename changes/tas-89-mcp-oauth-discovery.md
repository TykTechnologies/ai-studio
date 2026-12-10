---
section: fixes
group: Gateway
---
- **MCP clients discover AI Studio's authorization server** (TAS-89). The protected resource metadata's `authorization_servers` listed the authorization server's metadata URL instead of its issuer, so clients such as the MCP TypeScript SDK appended the well-known path again, got the web interface and stopped. It now lists the issuer (`AUTH_SERVER_URL`), on AI Studio and on edges, and under `BASE_PATH` AI Studio answers `/.well-known/oauth-authorization-server/<base path>` itself. See [MCP OAuth](docs/site/docs/mcp-oauth.md#resource-metadata-and-the-sse-endpoint).
