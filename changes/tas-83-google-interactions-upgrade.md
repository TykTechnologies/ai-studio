---
section: upgrade
group: Gateway
---
- **Calls to Google's Interactions API are refused** (TAS-83). `/v1beta/interactions`, and the same API on Vertex, now answer `400`, because the gateway cannot meter their usage. Use `generateContent` or `streamGenerateContent`. OpenCode 2.6.6 uses the Interactions API for Google by default. See [Proxy](docs/site/docs/proxy.md#google-s-interactions-api).
