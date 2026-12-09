---
section: upgrade
group: Gateway
---
- **Changing the host of an asset with Allow internal host on needs the switch again** (TAS-91, C-M6). An API client that updates an LLM's endpoint, a tool's spec server, a data source's connection string, an embedder's endpoint, a guardrail's connection URLs or a plugin's command to another host, on an asset whose **Allow internal host** switch is on, must be an administrator and must send `allow_internal_host: true` in the same request to keep the switch; without it the switch is turned off and the asset's new internal host is blocked. The admin forms send the switch's current value, so they keep it. See [Allow internal host, per asset](docs/site/docs/proxy.md#allow-internal-host-per-asset).
