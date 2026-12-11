---
section: upgrade
group: Gateway
---
- **The MCP `401` challenge uses `resource_metadata`, and edges need `AUTH_SERVER_URL`** (TAS-89). The `WWW-Authenticate` parameter that names the protected resource metadata is now RFC 9728's `resource_metadata` instead of `resource_metadata_uri`. A client that read the old name must read the new one. An edge that serves MCP tools advertises its own `AUTH_SERVER_URL` as the authorization server: set it to AI Studio's issuer, or MCP clients fail discovery through that edge. See [MCP OAuth](docs/site/docs/mcp-oauth.md#edges).
