---
section: security
group: Console and management API
---
- **Viewer and Editor cannot read tool decisions or vendor usage** (TAS-98). Both show data per developer: which tools an agent was allowed to use, and usage and seat cost at the vendor. Of the built-in roles, Owner, Administrator and Auditor can read them. Give other users the `tool-decisions:read` or `vendor-usage:read` permission with a custom role.
