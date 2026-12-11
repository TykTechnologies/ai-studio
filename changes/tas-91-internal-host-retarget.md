---
section: security
group: Gateway
---
- **An asset's Allow internal host switch no longer follows it to new hosts** (TAS-91, C-M6). The switch exempts an LLM's, tool's, data source's, embedder's, guardrail's, plugin's or MCP server's own hosts from the internal-address block, but a later edit could change those hosts and keep the exemption, so a user who could edit the asset but not set the switch could point it at any internal address. Now, with the switch on, only an administrator can change the hosts it covers (anyone else gets `403`), and the switch stays on only when the administrator sets it again in the same request. The plugin management API, object hooks, approved update submissions, version rollbacks and (Enterprise) Tyk Dashboard upstream changes turn it off when they change the hosts. See [Allow internal host, per asset](docs/site/docs/proxy.md#allow-internal-host-per-asset).
