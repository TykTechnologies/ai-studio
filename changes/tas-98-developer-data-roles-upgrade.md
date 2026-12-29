---
section: upgrade
group: Console and management API
---
- **Custom roles do not get the permissions for tool decisions and vendor usage** (TAS-98). Built-in roles are brought up to date at the first start: Owner, Administrator and Auditor can read this new data, Viewer and Editor cannot. An upgrade never changes a custom role, also one cloned from a built-in role. Edit the roles that need the data and add `tool-decisions:read` or `vendor-usage:read`; a role cloned from Auditor needs this too.
