---
section: upgrade
group: Single sign-on
---
- **Check SSO profiles that use a domain, or sign in existing accounts** (Enterprise, TAS-87). A profile **Domain** such as `example.com` no longer admits subdomains: change it to `.example.com` if users sign in from `eu.example.com`. A user whose account was provisioned by one profile can no longer sign in through another. A profile that should sign in local accounts created before SSO needs **Link Existing Users** on (profiles limited to registered users get it at upgrade). Saving a profile that maps to a team holding roles you do not hold now needs a full administrator.
