---
section: upgrade
group: Console and management API
---
- **Delegated role managers can only grant what they hold** (Enterprise). Automation that creates roles or assigns them with a custom role holding `roles:write` now gets `403 permission_denied` for any permission that role lacks, and for assigning or removing Administrator. Give that automation the permissions it hands out, or run it as a full administrator.
