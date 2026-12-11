---
section: upgrade
group: Console and management API
---
- **Single-administrator installations: set the approver variables to keep approving your own webhooks and Tyk connections** (TAS-95). `WEBHOOKS_REQUIRE_DIFFERENT_APPROVER` and `TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR` now default to `true`. Targets and connections that are already approved or active are not affected. To approve or activate ones you created yourself, as before, set the variable to `false` on every AI Studio replica, or add a second administrator.
