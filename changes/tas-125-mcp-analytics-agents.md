---
section: new
group: Tyk MCP servers
---
### MCP calls made with a token count for the agent

An MCP call made with a token from your identity provider is now recorded for the App, and so the agent, that its OAuth client is bound to (TAS-125, Enterprise). Before, only calls with a key from AI Studio were. This needs a server that accepts tokens of one issuer and nothing else.

The match by key alias is stricter: it now applies only to servers that accept access keys only. Calls to other servers that only the alias would match are counted for the server, without an App. Records from before the upgrade don't change.

See [Attribution](docs/site/docs/tyk-mcp-integration.md#attribution).
