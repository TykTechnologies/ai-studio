---
section: new
group: Tyk MCP servers
---
### MCP servers can see who is calling

A Tyk MCP proxy registered from AI Studio can exchange the caller's OAuth token at your identity provider, so the MCP server behind it sees the user instead of a shared credential (TAS-125, Enterprise). With Tyk 5.17 it can see the user and the agent. You can also give a remote server's tools other names and descriptions on Tyk 5.17, and add Tyk settings the wizard does not offer. Settings that need Tyk 5.17 appear only when the connection supports them.

See [Upstream identity](docs/site/docs/tyk-mcp-integration.md#upstream-identity).
