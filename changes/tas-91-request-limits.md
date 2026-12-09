---
section: security
group: Gateway
---
- **Request body limit, header timeout and client header denylist on the gateway** (TAS-91, C-L2, C-L3). Every gateway route now refuses a request body over `PROXY_MAX_REQUEST_BODY_BYTES` (64 MiB by default) with `413` before the vendor is called; until now bodies were read without a limit. AI Studio's gateway port and the Microgateway allow a client 30 seconds to send its request headers. The `/llm/` routes, and the `/ai/` and `/v1` routes that use them, no longer forward the caller's vendor credential headers, vendor account selectors (`OpenAI-Organization`, `OpenAI-Project`, `X-Goog-User-Project`), cookies or forwarding headers to the vendor. Embedded gateway and Microgateway. See [Request limits and client headers](docs/site/docs/proxy.md#request-limits-and-client-headers).
