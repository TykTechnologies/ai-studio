---
section: new
group: Tyk MCP servers
---
### Each MCP server's plan applies to that server

An App's key can have several MCP servers with a plan each, and every server gets the rate limit and quota of its own plan (TAS-84, Enterprise). Where Tyk needs it, AI Studio adds policies to the key that only state a server's limit. This needs a full-mode Tyk Dashboard connection; in broker mode the strictest plan on the key counts. If a server would get more calls than its own plan allows, AI Studio refuses the new key, server or policy bundle and says why. When other servers join or leave a key, the servers that stay keep the quota already used, as long as none of their limits changes.

See [Each server's own limit](docs/site/docs/tyk-mcp-integration.md#each-server-s-own-limit), also for how Tyk counts a key that goes from one server to several.
