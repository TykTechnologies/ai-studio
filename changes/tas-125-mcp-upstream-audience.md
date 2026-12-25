---
section: new
group: Tyk MCP servers
---
### Token exchange asks which tokens an MCP server accepts

For token exchange, an OAuth 2.1 MCP server has to accept tokens for its upstream's audience next to its own (TAS-125, Enterprise). An administrator accepts these audiences by name when registering the server, and when a push turns token exchange on or adds an audience. In the API, a dry run returns them as `upstream_audiences`, and the request sends them back as `accepted_upstream_audiences`. The `mcp-servers: execute` permission is not enough for this. It has two limits: a client that has a token for the upstream can call the server, and analytics do not name the calling agent, nor are its calls booked to an App. The audience must be the upstream's alone, and the server's page and notifications say what to check.

See [Accept tokens for the upstream's audience](docs/site/docs/tyk-mcp-integration.md#accept-tokens-for-the-upstream-s-audience).
