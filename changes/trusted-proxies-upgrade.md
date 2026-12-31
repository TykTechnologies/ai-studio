---
section: upgrade
group: Networking
---
- **Check `TRUSTED_PROXIES` if AI Studio or a Microgateway is behind a load balancer.** `X-Forwarded-For` now only counts if a trusted proxy sent it. Without the setting, that is any sender with a private address. Three setups need the setting:
  - **A load balancer with public addresses:** list them, or everyone behind it counts as one address, for example for the limit on sign-in attempts.
  - **Two proxies in a row:** list both, for the same reason.
  - **A load balancer that only passes connections on (TCP), or a Kubernetes Service that replaces the client's address with a node's:** set `none`. This applies with an empty setting too if its address is private, and AI Studio can't warn about it.

  Microgateway plugins on LLM requests now get the client's address in `RemoteAddr`, without a port. Before, it was the address and port of the connection. See [Trusted proxies](docs/site/docs/configuration.md#trusted-proxies).
