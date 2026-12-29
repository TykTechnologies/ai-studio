---
section: upgrade
group: Edges and control plane
---
- **Upgrade every AI Studio replica and every Microgateway before you let an issuer's agents use Workload Authorization Grants** (Enterprise, preview, TAS-154). An older AI Studio replica could approve a waiting agent without an administrator. An older Microgateway refuses the tokens and could accept a grant itself as an access token. Before a downgrade to a version before 2.4, switch grants off for every issuer and reject the agents that await approval. See [Before you switch it on](docs/site/docs/workload-authorization-grants.md#before-you-switch-it-on).
