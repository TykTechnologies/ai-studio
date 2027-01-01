---
section: security
group: Console and management API
---
- **Viewer and Editor cannot read vendor usage** (TAS-112, TAS-116). What vendors report, bypass findings and developer costs are data per developer, with names and email addresses. Reading them needs `vendor-usage:read`. Of the built-in roles, only Owner, Administrator and Auditor have it. See [Roles and permissions](docs/site/docs/rbac.md).
