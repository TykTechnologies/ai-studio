---
section: upgrade
group: Edges and control plane
---
- **Upgrade AI Studio and your Microgateways before clients send the `X-Tyk-Vcs-*` headers** (TAS-114). Older versions don't know these headers and can pass them on to the model provider. Without the upgrade, there is no cost by repository for calls through that gateway. See [Cost by Repository](docs/site/docs/coding-agent-repository-cost.md#what-you-need).
