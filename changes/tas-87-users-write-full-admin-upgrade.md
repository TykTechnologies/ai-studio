---
section: upgrade
group: Console and management API
---
- **Custom roles with `users:write` can no longer manage administrator accounts.** Scripts or service accounts that set `is_admin`, or manage Owner or Administrator accounts (password, API key, disable, delete), with a custom role now get `403 permission_denied`. Run them as a full administrator (Owner or Administrator).
