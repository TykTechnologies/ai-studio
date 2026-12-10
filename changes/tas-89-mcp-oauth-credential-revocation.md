---
section: security
group: Gateway
---
- **MCP OAuth tokens end with the App, its key or the user** (TAS-89). Deactivating or deleting an App, or deactivating, regenerating or deleting its key, revokes the MCP OAuth tokens issued for that App. Disabling or deleting a user revokes that user's tokens. Before, an issued access token kept working until it expired. Edges drop the tokens when the revocation event arrives, or at their next snapshot. See [MCP OAuth](docs/site/docs/mcp-oauth.md#reuse-and-revocation).
