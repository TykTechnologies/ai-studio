---
section: security
group: Gateway
---
- **The Microgateway plugin adapter logs hook metadata only** (TAS-67). The adapter that converts plugin hook inputs logged the caller's credential, the request headers (including `Authorization`) and the request and response bodies at debug level. It also logged a request body of an unexpected type at error level, so that line appeared without debug. It now logs only metadata: hook type, method, path, body length, header count, request ID and whether a credential was present. In this release the Microgateway's hooks call the plugin manager directly rather than through this conversion, so the change hardens the adapter for any future use.
