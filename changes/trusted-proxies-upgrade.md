---
section: upgrade
group: Networking
---
- **Check `TRUSTED_PROXIES` if AI Studio or a Microgateway is behind a load balancer or on a private network.** `X-Forwarded-For` now only counts if a trusted proxy sent it. Without the setting, that is any sender with a private address. Four setups need the setting:
  - **A load balancer with public addresses:** list them, or everyone behind it counts as one address, for example for the limit on sign-in attempts.
  - **Two proxies in a row:** list both, for the same reason.
  - **A load balancer that only passes connections on (TCP), or a Kubernetes Service that replaces the client's address with a node's:** set `none`. If its address is private, do this even if you never set `TRUSTED_PROXIES`: AI Studio can't warn about it.
  - **No proxy, and clients on a private network:** set `none`. If others come through a proxy, list the proxy instead.

  The widest ranges are `/8` for IPv4 and `/16` for IPv6. With a wider one, such as `fd00::/8`, AI Studio and the Microgateway don't start.

  Microgateway plugins on LLM requests now get the client's address in `RemoteAddr`, without a port. Before, it was the address and port of the connection, and on routes such as `/ai/` that of the gateway itself. See [Trusted proxies](docs/site/docs/configuration.md#trusted-proxies).
