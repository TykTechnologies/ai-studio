---
section: upgrade
group: Gateway
---
- **`GATEWAY_MAX_REQUEST_SIZE` is gone from the Microgateway.** It never limited anything, although the shipped configuration files set it to 10 MB. The limit that works is `PROXY_MAX_REQUEST_BODY_BYTES`, 64 MiB by default. A configuration that still has the old setting keeps working, and the Microgateway logs a warning at each start until you remove the line. If you had lowered it on purpose, set `PROXY_MAX_REQUEST_BODY_BYTES` instead, in bytes. See [Request limits and client headers](docs/site/docs/proxy.md#request-limits-and-client-headers).
