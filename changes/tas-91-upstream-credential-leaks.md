---
section: security
group: Gateway
---
- **Google AI keys no longer appear in URLs, logs or analytics** (TAS-91, C-H3, C-L1). The gateway sends a Google AI LLM's key in the `x-goog-api-key` header only. It used to add the key to the URL as well, so a failed call could write the key into the gateway's error log and the proxy log. A client's own `key=` parameter (its App key) is now removed before the request reaches Google. Studio Chat and Google AI embedders send the key in the header too. Failed vendor calls are logged and recorded without the upstream URL's query string. Streaming requests, Bedrock included, no longer follow a vendor's redirect, which could send the request and its credential to another host. Embedded gateway and Microgateway. See [Upstream credentials and errors](docs/site/docs/proxy.md#upstream-credentials-and-errors).
