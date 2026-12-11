---
section: security
group: Gateway
---
- **MCP endpoints no longer build URLs from the request's Host** (TAS-91, C-M8). A tool's SSE transport used to give clients an absolute message URL built from the `Host` of the first request after a start or tool change, so one caller could send every later client's messages to a host of its choosing. The URL is now relative. The OAuth protected resource metadata uses `PROXY_OAUTH_METADATA_URL` or `PROXY_URL` only, never the `Host` header. Embedded gateway and Microgateway. See [MCP OAuth](docs/site/docs/mcp-oauth.md#resource-metadata-and-the-sse-endpoint).
