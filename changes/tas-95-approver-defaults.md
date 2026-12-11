---
section: security
group: Console and management API
---
- **Webhook targets and Tyk connections need a second administrator** (TAS-95). By default, the administrator who submitted a webhook target can no longer approve it, and the administrator who created a Tyk Dashboard connection can no longer activate it: another administrator must. The Webhooks page does not offer the submitter Approve, and the target API shows `submitted_by_user_id`. The refusal (HTTP 403) names the setting that turns this off: `WEBHOOKS_REQUIRE_DIFFERENT_APPROVER=false` or `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR=false`. See [Webhooks](docs/site/docs/webhooks.md) and [Tyk MCP integration](docs/site/docs/tyk-mcp-integration.md).
