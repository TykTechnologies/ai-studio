---
section: security
group: Console and management API
---
- **Log exports are readable only by the Studio user** (TAS-95). The export folder (`EXPORT_STORAGE_PATH`) is created with mode 0700, and an existing one is changed to 0700; each export file is written with 0600 instead of 0644.
- **The audit trail records every write whose URL contains a skipped word** (TAS-95). Streaming and polling routes are skipped by route now, not by a substring of the URL, so a write such as `PUT /rate-limit-settings/stream-eu` is recorded. See [Audit trail](docs/site/docs/audit-trail.md).
- **Only an administrator can let a Tyk connection reach internal hosts** (TAS-95). The **allow internal host** switches on Tyk Dashboard and Gateway connections (and the MDCB one) needed the `execute` action on connections; they now need an administrator, as on every other asset. While a switch is on, only an administrator may change the URLs it covers. See [Tyk MCP integration](docs/site/docs/tyk-mcp-integration.md).
