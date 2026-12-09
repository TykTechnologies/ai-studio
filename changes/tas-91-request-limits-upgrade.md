---
section: upgrade
group: Gateway
---
- **Vendors no longer receive the caller's account selectors, cookies or forwarding headers** (TAS-91, C-L3). A client that chose an OpenAI organization or project, or a Google billing project, with `OpenAI-Organization`, `OpenAI-Project` or `X-Goog-User-Project` now gets the LLM's own account: configure that on the LLM. `X-Forwarded-For` and the other `X-Forwarded-*` headers are no longer sent, and the gateway adds none, so the vendor no longer sees the caller's address. A request body over 64 MiB is refused with `413`; raise `PROXY_MAX_REQUEST_BODY_BYTES` if your clients send larger ones. See [Request limits and client headers](docs/site/docs/proxy.md#request-limits-and-client-headers).
