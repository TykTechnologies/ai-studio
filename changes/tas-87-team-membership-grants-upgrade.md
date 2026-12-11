---
section: upgrade
group: Console and management API
---
- **Team managers can only add members to teams within their own permissions** (Enterprise). Automation that manages team membership with a custom role (`groups:write` or `users:write`) now gets `403 permission_denied` when it adds members to a team holding roles it lacks, or removes a full administrator from a team holding Administrator, or deletes such a team while a full administrator is a member. Run that automation as a full administrator, or give its role the permissions it hands out.
