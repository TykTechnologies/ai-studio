---
section: upgrade
group: Console and management API
---
- **Rotate the App keys handed out through MCP OAuth** (TAS-89). Before 2.4.0, an MCP client that signed in through OAuth received the selected App's API key. Clients keep that key, which never expires, until they sign in again. Rotate the key of every App that users picked on the OAuth consent page; the clients then sign in again and receive expiring tokens. Access tokens now expire after `OAUTH_ACCESS_TOKEN_TTL` (default 1 hour), so a client has to use its refresh token. A client that sends two refreshes with the same refresh token at once is treated as replaying a stolen token: one refresh succeeds, the other revokes every token of that sign-in, and the user signs in again. Clients must serialize their refreshes. See [MCP OAuth](docs/site/docs/mcp-oauth.md#upgrading-to-240).
