---
section: security
group: Single sign-on
---
- **SSO profiles link existing accounts only when told to** (Enterprise, TAS-87). SSO profiles have a new **Link existing users** setting (`link_existing_users`), off by default. It controls whether the profile may sign someone in to a local account that already exists with the same email. Only a full administrator can create or edit a profile with it on, so `sso-profiles:write` alone can no longer point a profile at accounts it did not provision. See [SSO Integration](docs/site/docs/sso.md#configuration-admin).
