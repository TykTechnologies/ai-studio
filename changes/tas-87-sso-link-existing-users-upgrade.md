---
section: upgrade
group: Single sign-on
---
- **SSO profiles have Link existing users off by default** (Enterprise). Profiles start with `link_existing_users` off after the upgrade. Turn it on, as a full administrator, for any profile whose users already had local accounts before SSO. Automation that creates or edits such a profile with a custom role holding `sso-profiles:write` now gets `403 permission_denied`; run it as a full administrator.
