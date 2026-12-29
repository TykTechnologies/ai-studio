---
section: upgrade
group: Edges and control plane
---
- **Edge gateways may show Pending once after the upgrade.** The configuration checksum no longer covers agents and OAuth clients, so it changes for a namespace that has any. Push once to clear it. A Microgateway older than 2.4 still learns of new MCP access tokens and OAuth clients only from a push, and goes on accepting the MCP access tokens of a suspended or revoked agent until they expire or you push. AI Studio does not show it as Pending for either: upgrade it, or push after registering a client and after suspending or revoking an agent.
