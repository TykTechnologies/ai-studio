---
section: fixes
group: Single sign-on
---
- **SAML sign-in through a browser is no longer refused by the CSRF check** (Enterprise). The identity provider posts the SAML response to `/auth/{profileId}/saml/callback` from its own sign-in page, and that form can't carry AI Studio's CSRF token. So the CSRF check refused it with `403 - CSRF token not found`, and both SP-initiated and IdP-initiated SAML sign-in failed. The SAML callback is now exempt from the CSRF check; the signature, audience and `InResponseTo` checks on the SAML response protect it. OIDC and social sign-in were not affected, and their callbacks keep the CSRF check. See [SSO Authentication Endpoints](docs/site/docs/sso.md#sso-authentication-endpoints).
