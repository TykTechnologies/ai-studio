---
section: new
group: Tyk MCP servers
---
### Some MCP calls made with a token count for the agent

An MCP call made with a token from your identity provider can now be recorded for the App, and so the agent, that its OAuth client is bound to (TAS-125, Enterprise). This needs an approved binding, with no other binding for the same client in another App or tenant, and a server that uses OAuth 2.1, accepts tokens of exactly one issuer and nothing else, and that the App already has in AI Studio. In practice, the server was added to the App while it still accepted keys, because a server that accepts tokens only [cannot be attached to an App](docs/site/docs/tyk-mcp-integration.md#servers-without-keys). All other calls with a token are counted for the server only.

The match by key alias is stricter: it now applies only to servers that accept access keys only. Calls to other servers that only the alias would match are counted for the server, without an App. Records from before the upgrade don't change.

See [Attribution](docs/site/docs/tyk-mcp-integration.md#attribution).
