---
section: security
group: Edges and control plane
---
- **Edge gateways apply a stricter guardrail capability without waiting for a push.** When a change to an App's tools, data sources, MCP servers or plugin resources cleared its guardrail capability, edges got the change within minutes but kept the old capability, and the guardrail exceptions it allowed, until the next configuration push. Now the two arrive together, and an edge applies the stricter of the pushed and the current capability. A more relaxed capability still needs a push. Upgrade every AI Studio replica and Microgateway to get this; until then, push after such a change. See [Guardrail exceptions](docs/site/docs/edge-gateways.md#guardrail-exceptions).
