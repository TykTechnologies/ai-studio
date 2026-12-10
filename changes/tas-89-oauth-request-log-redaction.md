---
section: security
group: Console and management API
---
- **The debug request log no longer shows OAuth codes, PKCE values or tokens** (TAS-89). With debug logging on, the request log showed the full `/oauth/authorize` and callback query, including `code_challenge`, `state` and authorization codes. The values of `code`, `code_challenge`, `code_verifier`, `state`, `client_secret`, `refresh_token` and `access_token` are now logged as `REDACTED`.
