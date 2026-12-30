---
section: upgrade
group: Guardrails and filters
---
- **Upgrade every AI Studio replica before you set a filter to log-only** (TAS-113). A replica on an older release enforces the filter, and so do the Microgateways that get their configuration from it. Older Microgateways don't get log-only filters: while one is in a namespace, no Microgateway there runs them. See [Log-only mode](docs/site/docs/filters.md#edge-gateways).
