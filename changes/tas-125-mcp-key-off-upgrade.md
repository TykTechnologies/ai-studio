---
section: upgrade
group: Tyk MCP servers
---
- **Set `enable_update_key_by_hash: true` on Tyk Dashboards that hash their keys** (TAS-125). AI Studio needs it to pause, resume or narrow an MCP key, and to give an agent one. `enable_delete_key_by_hash: true` is recommended, so that a revoked key is deleted. Direct Tyk Gateway connections need neither. See [Dashboard settings for keys](docs/site/docs/tyk-mcp-integration.md#dashboard-settings-for-keys).
