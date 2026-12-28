---
section: new
group: Tyk MCP servers
---
### One MCP endpoint for an App's servers

On Tyk 5.17, an App's owner can turn on an aggregator: one MCP endpoint for all the App's servers on a Tyk connection (TAS-125, Enterprise). It is off by default. The aggregator applies its servers' limits and blocked tools. Servers that need the caller's identity must still be called directly, because Tyk does not pass it through an aggregator. A remote server you register in AI Studio must answer at an address that ends in `/mcp`. Before such a server can join an aggregator, someone with the `mcp-servers: execute` permission prepares it once, with **Prepare for aggregators** on the server's page or by saving the App's aggregator. AI Studio then moves `/mcp` into its proxy's listen path and upstream URL in Tyk; clients keep their URL.

See [One endpoint for an App's servers](docs/site/docs/tyk-mcp-integration.md#one-endpoint-for-an-app-s-servers).
