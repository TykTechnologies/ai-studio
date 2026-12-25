---
section: upgrade
group: Gateway
---
- **A stream that the vendor breaks off now ends with an error for the client** (TAS-83). When a vendor's connection broke in the middle of a streamed answer, the gateway ended its own answer normally. Some coding agents then asked again and again, each time as a paid call. Now the client's connection breaks too, as it does without the gateway. An application that took such an answer for a complete one gets an error from its HTTP library or SDK. See [Proxy](docs/site/docs/proxy.md#upstream-credentials-and-errors).
