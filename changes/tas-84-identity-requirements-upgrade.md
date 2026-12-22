---
section: upgrade
group: Edges and control plane
---
- **Upgrade Microgateways before you set identity requirements** (TAS-84). An older Microgateway ignores them, so AI Studio refuses to save them (409) while one that would receive the LLM or data source is connected.
