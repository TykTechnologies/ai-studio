---
section: new
group: Tyk MCP servers
---
### Notifications about MCP servers to check

On connections that are not in full mode, AI Studio does not change the proxies. Administrators now get a notification that lists the MCP servers to check there: which credentials their upstream gets, and whether it may have them (TAS-127, Enterprise). Another notification names the servers whose OAuth 2.1 calls Tyk refuses because `stripAuthorizationData` is set, which AI Studio leaves on while another sign-in method is in use.

See [OAuth 2.1 consumer authentication](docs/site/docs/tyk-mcp-integration.md#oauth-2-1-consumer-authentication).
