---
section: security
group: Console and management API
---
- **Sessions end on the server, and a password reset ends them** (TAS-90). A session cookie used to keep working after `SESSION_DURATION` if the browser, or anyone with a copy, kept it. Studio now stores when each session ends and refuses the cookie after that. Changing a password through an emailed reset link now also ends the sessions the old password opened, as an administrator's change already did. See [User Management](docs/site/docs/user-management.md#authentication-methods).
