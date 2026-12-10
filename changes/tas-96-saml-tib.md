---
section: security
group: Dependencies
---
- **SAML and identity broker dependencies updated** (TAS-96). Enterprise Edition SSO now uses `github.com/crewjam/saml` 0.5.2, which fixes GO-2026-6909 in the processing of SAML responses at the public SAML callback. The embedded identity broker (`tyk-identity-broker`) 1.8.4 decrypts encrypted OIDC ID tokens with `go-jose` v4 and an explicit algorithm allow-list, which fixes CVE-2026-116587, CVE-2026-116585 and CVE-2026-116586. `go-jose` v3 is no longer built into AI Studio, the Enterprise Edition or the Microgateway. See [SAML identity provider requirements](docs/site/docs/sso.md#saml-identity-provider-requirements).
