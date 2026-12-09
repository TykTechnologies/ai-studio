---
section: upgrade
group: Console and management API
---
- **Tyk connection internal-host switches need an administrator** (TAS-95). Roles with `execute` on `tyk-connections` can no longer set or clear **allow internal host** (or the MDCB switch), or change a connection's Dashboard, gateway node or MDCB URL while its switch is on: the API answers 403 and the form hides the switches. Existing connections keep their switches.
