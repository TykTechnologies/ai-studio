---
section: upgrade
group: Edges and control plane
---
- **Edge gateways may show Pending once after the upgrade.** The configuration checksum no longer covers agents and OAuth clients. It changes for every namespace once AI Studio has an OAuth client, because all namespaces share those, and for a namespace that has agents. It clears when the edge reconnects to an upgraded AI Studio, or when you push. A Microgateway older than 2.4 still learns of new MCP access tokens and OAuth clients only with its next configuration, when you push or it restarts or reconnects, and until then goes on accepting the unexpired MCP access tokens of a suspended or revoked agent. AI Studio does not show it as Pending for either: upgrade it, or push after registering a client and after suspending or revoking an agent.
