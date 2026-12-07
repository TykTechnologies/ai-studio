---
section: fixes
group: Gateway
---
- **The Microgateway plugin adapter logs hook metadata only** (TAS-67). Microgateway request hooks don't go through this adapter, so no credentials reached the logs, but its debug logging included the credential, headers and bodies. It now logs only metadata: hook type, method, path, body length, header count, request ID and whether a credential was present.
