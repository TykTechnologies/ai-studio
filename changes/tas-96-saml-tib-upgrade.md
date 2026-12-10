---
section: upgrade
group: Single sign-on
---
- **SAML identity providers must send a bearer subject confirmation and an audience restriction** (TAS-96). From 2.4.0, AI Studio refuses a SAML response unless the assertion has a `SubjectConfirmation` with the bearer method and an `AudienceRestriction` naming AI Studio's SP entity ID. An encrypted assertion must use `rsa-oaep-mgf1p` key transport; `rsa-1_5` is no longer decrypted. Mainstream identity providers send the subject confirmation and audience restriction by default. Check yours, including its encryption settings, before upgrading; otherwise SAML sign-in fails after the upgrade. See [SAML identity provider requirements](docs/site/docs/sso.md#saml-identity-provider-requirements).
