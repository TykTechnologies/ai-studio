---
section: upgrade
group: Edges and control plane
---
- **Upgrade edges with AI Studio for MCP OAuth tokens** (TAS-89). A Microgateway older than 2.4.0 cannot look up an MCP OAuth access token issued after its last snapshot, so it refuses new tokens until the next snapshot reaches it. Tokens are not part of the configuration checksum, so such an edge does not show as Stale. It also ignores the `oauth.tokens.revoked` event, so a revoked token keeps working on it until its next snapshot or the token's expiry. A 2.4.0 edge looks new tokens up on AI Studio and refuses them when AI Studio cannot be reached. See [MCP OAuth](docs/site/docs/mcp-oauth.md#edges).
