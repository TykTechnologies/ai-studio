---
section: upgrade
group: Schema
---
- **Schema 100: three small additions** (TAS-154). AI Studio adds them on start: the columns `accept_wag` and `wag_token_ttl_seconds` on `token_issuers`, and `origin` on `app_token_bindings`. All three have defaults that leave existing issuers and clients as they are. The minimum reader stays at 94.
