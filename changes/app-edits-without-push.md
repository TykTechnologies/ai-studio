---
section: fixes
group: Edges and control plane
---
- **App edits reach connected edges without a push, however the client signs in.** Changes to an App's access, budget, plugin resources and tracing settings, and deleting an App, arrive within 5 minutes (`EDGE_TOKEN_CACHE_TTL`). With full credential sync they arrive with the next sync, removed access included. Models, tools, filters, plugins and routers still wait for a push, and so do an App's approved guardrail exceptions, its approved prompt templates and a more relaxed guardrail capability. Both AI Studio and the Microgateway need 2.4. See [Why changes wait for a push](docs/site/docs/edge-gateways.md#why-changes-wait-for-a-push).
