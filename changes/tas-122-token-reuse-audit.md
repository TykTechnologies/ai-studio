---
section: security
group: Console and management API
---
- **The audit trail records a reused OAuth token** (TAS-122, Enterprise). When a refresh token or authorization code is presented a second time and its sign-in is revoked, the audit trail gets one **OAuth Token Reuse** entry that names the endpoint. For Claude Code's sign-in client, a used refresh token is only refused (**OAuth Token Refused**), and a sign-in that is ended because the user signed in again soon after gets an **OAuth Sign-In Revoked** entry. See [MCP OAuth](docs/site/docs/mcp-oauth.md#reuse-and-revocation).
