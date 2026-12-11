---
section: security
group: Console and management API
---
- **More upstream credentials are masked or refused** (TAS-95).
  - Stored Tyk MCP definitions now mask credential-looking headers added by per-operation request transforms, and secret settings under `server.authentication`, not only the global transform and `upstream.authentication`.
  - An upstream URL with a credential in its query string (`?api_key=`, `?token=`, a presigned URL's `X-Amz-Signature`, `?jwt=`, `?private_key=`, ...) is refused when an MCP server is registered, and so is one whose query string does not parse (a `;` separator or a bad `%`-escape).
  - Webhook payloads strip the user, the password and secret-looking query values from URLs in any field.

  See [Tyk MCP integration](docs/site/docs/tyk-mcp-integration.md) and [Webhooks](docs/site/docs/webhooks.md).
