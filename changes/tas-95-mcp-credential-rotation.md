---
section: security
group: Console and management API
---
- **MCP key rotation no longer lifts a suspension or hides a failed revoke** (TAS-95).
  - Only an active Tyk MCP key can be rotated; rotating a suspended one is refused with "resume it first".
  - A rotation whose new key cannot be minted leaves the old key as it was. It used to make a suspended key active again.
  - A rotation whose old key cannot be revoked on the Dashboard leaves that key "rotating out" with the error, visible to the owner and to administrators. It is audited, and each connection sync retries the revoke until it succeeds.

  See [Tyk MCP integration](docs/site/docs/tyk-mcp-integration.md#minting).
