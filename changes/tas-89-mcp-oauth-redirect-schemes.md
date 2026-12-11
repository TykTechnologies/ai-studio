---
section: security
group: Console and management API
---
- **MCP OAuth accepts only reverse-domain or known private-use redirect schemes** (TAS-89). Registration accepted any private-use scheme, such as `evil:` or `chrome-extension:`. Any installed application can claim a short scheme, so the authorization code could reach the wrong application. A private-use scheme must now be one of:
  - reverse-domain (`com.example.app:`), as RFC 8252 recommends;
  - a known MCP client's scheme: `cursor:`, `vscode:` or `vscode-insiders:`;
  - listed in `OAUTH_EXTRA_REDIRECT_SCHEMES`.

  See [MCP OAuth](docs/site/docs/mcp-oauth.md#redirect-uris).
