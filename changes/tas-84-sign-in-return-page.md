---
section: fixes
group: Single sign-on
---
- **Signing in with SSO opens the page you were on** (TAS-84), for example a link to approve a device, instead of always the dashboard or portal. This works for OIDC, SAML and LDAP. See [SSO](docs/site/docs/sso.md#the-page-after-signing-in).
- **An OAuth authorization link opened while signed out shows the login page** (TAS-84) and then continues. Before, the browser showed a JSON error.
