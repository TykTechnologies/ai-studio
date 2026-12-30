---
section: fixes
group: Edges and control plane
---
- **App edits reach connected edges without a push, however the client signs in.** An edge fetched a changed App again only for clients that use the App's key. With an identity provider, workload authorization grant or MCP token, a model removed from an App stayed usable and a budget reset had no effect until the next push, while the edge showed **In Sync**. With full credential sync, only an App's models followed an edit, not its tools, data sources and routers. Edits now arrive within 5 minutes (`EDGE_TOKEN_CACHE_TTL`), or with the next sync under full credential sync, and a deleted App is dropped too. Models, tools, filters, plugins and routers still wait for a push. Both AI Studio and the Microgateway need 2.4. See [Why changes wait for a push](docs/site/docs/edge-gateways.md#why-changes-wait-for-a-push).
