---
section: config
group: Gateway
---
- **`PROXY_MAX_REQUEST_BODY_BYTES` and `PROXY_STRIP_CLIENT_HEADERS`** (TAS-91). The largest request body the gateway reads (default 64 MiB), and client headers to remove before a vendor call in addition to the built-in list (a trailing `*` names a prefix). AI Studio and the Microgateway read the same names. See [Configuration](docs/site/docs/configuration.md#gateway-request-limits).
