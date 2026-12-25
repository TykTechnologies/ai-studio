---
section: fixes
group: Tyk MCP servers
---
- **Secrets stay with their entry when you edit a list in an MCP definition** (TAS-127). A push matches masked values in a list, such as the token exchange providers, by the entry's name and endpoints, so you can remove, add and reorder entries. After renaming an entry or changing its endpoint, enter its secrets again. See [Tyk Dashboard MCP Integration](docs/site/docs/tyk-mcp-integration.md#choosing-the-tools-of-a-remote-server).
