---
section: security
group: Console and management API
---
- **Sign-in is throttled and gives nothing away** (TAS-90). Failed logins are now limited per email address and per client IP. So are forgot-password and resend-verification requests, password resets, registrations and `/oauth/token` requests. Past a limit, Studio answers `429` with `Retry-After`.
  - Forgot-password and resend-verification now answer the same way for every address. Before, an address without an account returned an error, which revealed which addresses have accounts.
  - A login for an unknown address takes as long as one with a wrong password.
  - An API key in `?token=` is now accepted only on the chat and agent streams. Every other route needs the `Authorization` header.

  The limits are counted per Studio replica. The per-IP limits trust `X-Forwarded-For` from any client, so the per-email limits are the main protection. See [User Management](docs/site/docs/user-management.md#authentication-methods).
