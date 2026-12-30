---
section: fixes
group: Console and management API
---
- **The OAuth endpoints answer 429 and database outages in the OAuth error format** (TAS-154). The `429` for too many requests and the `503` for an unavailable database had AI Studio's own `errors` list on the token, device authorization and revocation endpoints, so OAuth client libraries found no `error`. The answer is now `"error": "temporarily_unavailable"` with an `error_description`. The status codes and `Retry-After` are unchanged. A script that reads `errors[0].code` on these endpoints must read `error` instead.
