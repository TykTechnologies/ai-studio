---
section: upgrade
group: Single sign-on
---
- **Most SSO profiles stop linking existing accounts** (Enterprise). On upgrade, profiles limited to registered users (`sso_only_for_registered_users`) get `link_existing_users` on, so they keep signing in to existing accounts. Every other profile gets it off. A full administrator can turn it on for a profile whose users already had local accounts before SSO. Automation that creates or edits a profile with linking on, using a custom role that holds `sso-profiles:write`, now gets `403 permission_denied`; run it as a full administrator.
