---
section: upgrade
group: Gateway
---
- **Gateway error responses no longer include the underlying error** (TAS-91, C-L1). When the gateway cannot complete a request (an unreachable vendor, a timeout, a dropped connection, a failed tool call), the JSON error body has `status` and `message`, and no `error` field. The underlying error, which could hold upstream URLs and internal addresses, is in the gateway's log. A client that read `error` should read `message`. A refusal by the outbound network policy and an unusable LLM credential still give their reason in `message`, and a spent budget still gives its reason in `error`. See [Upstream credentials and errors](docs/site/docs/proxy.md#upstream-credentials-and-errors).
