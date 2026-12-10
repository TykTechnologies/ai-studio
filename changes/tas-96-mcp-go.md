---
section: security
group: Dependencies
---
- **MCP library updated** (TAS-96). AI Studio, the Enterprise Edition and the Microgateway now use `github.com/mark3labs/mcp-go` 1.8.0, which fixes GO-2026-6911 (redirects and SSE endpoint origins in the MCP client transport). With the new library, the tool MCP endpoints (`/tools/{slug}/mcp` and `/tools/{slug}/mcp/sse`) also accept clients that speak MCP protocol version 2026-07-28.
