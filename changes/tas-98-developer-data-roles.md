---
section: security
group: Console and management API
---
- **Viewer and Editor cannot read tool decisions or vendor usage** (TAS-98). Both are new and show data per developer: what tool rules decided about an agent's tool calls, and usage and seat cost at the vendor. Reading them needs `tool-decisions:read` or `vendor-usage:read`. Of the built-in roles, only Owner, Administrator and Auditor have these. See [Roles and permissions](docs/site/docs/rbac.md).
