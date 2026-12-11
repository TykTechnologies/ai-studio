---
section: security
group: Console and management API
---
- **The debug request log no longer shows OAuth codes, PKCE values, tokens or secrets** (TAS-89). With debug logging on, the request log showed full query strings. These included `code_challenge`, `state` and authorization codes on `/oauth/authorize` and its callback, and the password-reset and email-verification `token`. The values of `code`, `code_challenge`, `code_verifier` and `state` are now logged as `REDACTED`. So is any query parameter whose name contains `token`, `secret`, `password`, `passwd`, `key`, `signature`, `credential` or `auth`.
