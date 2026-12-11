---
section: upgrade
group: Console and management API
---
- **API keys in `?token=` work only on the chat and agent streams.** A script that passes its key as `?token=` to any other route now gets `401`. Send the key in the `Authorization: Bearer` header instead.
- **Automation that signs in repeatedly can be throttled.** Scripts that call `/auth/login`, `/auth/forgot-password` or `/oauth/token` in a tight loop may get `429` with `Retry-After`. API keys are not throttled this way.
