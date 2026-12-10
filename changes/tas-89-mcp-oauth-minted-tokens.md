---
section: security
group: Console and management API
---
- **MCP OAuth issues short-lived tokens instead of the App's API key** (TAS-89). Before this change, the token endpoint answered a sign-in with the selected App's API key. That key never expired and worked on the App's LLM, datasource and `/ai` routes as well as on its tools. The endpoint now issues an access token (`mcpat_…`, valid for `OAUTH_ACCESS_TOKEN_TTL`, default 1 hour) and a single-use refresh token (`mcprt_…`, valid for `OAUTH_REFRESH_TOKEN_TTL`, default 30 days). The access token works only on the MCP routes of the App's tools. The `refresh_token` grant rotates the refresh token on each use. A refresh token or an authorization code presented a second time revokes every token issued from that sign-in, on AI Studio and on edges. Edges look up a token issued after their last snapshot on AI Studio by its hash, so a new token works on an edge from its first request. See [MCP OAuth](docs/site/docs/mcp-oauth.md#tokens).
